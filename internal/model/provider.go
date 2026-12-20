package model

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"tuktuk/internal/plan"
	"tuktuk/internal/workspace"
)

const (
	maxResponseBytes = 1 << 20
	maxEventBytes    = 256 << 10
	maxOutputTokens  = 4096
)

var (
	ErrTokenCap            = errors.New("model output token cap must be between 1 and 4096 when configured")
	ErrTokenCapUnsupported = errors.New("model endpoint does not support a configured output token cap")
)

// A direct HTTP/1 exchange on a fresh connection has no redirects, proxy or
// transport retry. TLS certificate verification remains on for HTTPS.
func newTransport() *http.Transport {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	dial := &net.Dialer{Timeout: 5 * time.Second, FallbackDelay: -1}
	return &http.Transport{
		Protocols:              protocols,
		DialContext:            dial.DialContext,
		TLSHandshakeTimeout:    5 * time.Second,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 64 << 10,
	}
}

func (s service) exchange(ctx context.Context, method, endpoint, mode, credential string, body []byte, accept string) (*http.Response, error) {
	var input io.Reader
	if body != nil {
		input = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, input)
	if err != nil {
		return nil, err
	}
	req.GetBody = nil
	if mode == "anthropic" {
		req.Header.Set("X-Api-Key", credential)
		req.Header.Set("Anthropic-Version", "2023-06-01")
	} else if credential != "" {
		req.Header.Set("Authorization", "Bearer "+credential)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", accept)
	return s.transport.RoundTrip(req)
}

func readJSON(r io.Reader, limit int64, out any) error {
	lr := &io.LimitedReader{R: r, N: limit + 1}
	err := json.UnmarshalRead(lr, out)
	if lr.N == 0 {
		return ErrOutputLimit
	}
	if err != nil {
		return ErrUnavailable
	}
	return nil
}

type catalogWire struct {
	Data []struct {
		ID string `json:"id"`
	} `json:"data"`
	Models []struct {
		Slug        string `json:"slug"`
		Visibility  string `json:"visibility"`
		DisplayName string `json:"display_name"`
	} `json:"models"`
}

func (s service) catalog(ctx context.Context, g grant, bearer string) ([]string, map[string]string, error) {
	// Custom endpoints need not implement discovery. Only the operator's
	// explicit IDs are selectable; authentication happens on the approved POST.
	if customMode(g.Mode) {
		return g.Models, nil, nil
	}
	return s.readCatalog(ctx, g, bearer, g.allows)
}

func (s service) readCatalog(ctx context.Context, g grant, bearer string, allow func(string) bool) ([]string, map[string]string, error) {
	if ctx.Err() != nil {
		return nil, nil, ErrUnavailable
	}
	res, err := s.exchange(ctx, http.MethodGet, g.URL+"/models", g.Mode, bearer, nil, "application/json")
	if err != nil {
		return nil, nil, ErrUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		if err := admissionError(res, g.Mode == "chatgpt"); err != nil {
			return nil, nil, err
		}
		return nil, nil, ErrUnavailable
	}
	var result catalogWire
	if readJSON(res.Body, maxResponseBytes, &result) != nil {
		return nil, nil, ErrUnavailable
	}
	var models []string
	var labels map[string]string
	seen := make(map[string]bool)
	add := func(name string) bool {
		if seen[name] || !allow(name) {
			return false
		}
		seen[name] = true
		models = append(models, name)
		return true
	}
	if g.Mode == "chatgpt" {
		if result.Models == nil {
			return nil, nil, ErrUnavailable
		}
		for _, m := range result.Models {
			if m.Visibility == "list" && add(m.Slug) && validLabel(m.DisplayName) {
				if labels == nil {
					labels = make(map[string]string)
				}
				labels[m.Slug] = m.DisplayName
			}
		}
	} else {
		if result.Data == nil {
			return nil, nil, ErrUnavailable
		}
		for _, m := range result.Data {
			add(m.ID)
		}
	}
	return models, labels, nil
}

func validLabel(label string) bool {
	return label != "" && len(label) <= 256 && strings.IndexFunc(label, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}) == -1
}

type turnInput struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type turnRequest struct {
	Model           string      `json:"model"`
	Input           []turnInput `json:"input"`
	Store           bool        `json:"store"`
	Stream          bool        `json:"stream"`
	MaxOutputTokens int         `json:"max_output_tokens,omitzero"`
}

// The text adapter uses one bound account and credential; it never falls
// back to another provider or sends any uninspected request data.
func (s service) inferText(ctx context.Context, root *os.Root, input TextRequest) (TextOutput, error) {
	account, name := input.Account, input.Model
	ctx, cancel := context.WithTimeout(ctx, inferTimeout)
	defer cancel()
	c, err := load(root)
	if err != nil {
		return TextOutput{}, err
	}
	g, err := c.allowed(account)
	if err != nil {
		return TextOutput{}, err
	}
	if !g.allows(name) {
		return TextOutput{}, ErrNotAllowed
	}
	if input.RequireInspection && len(g.Inspection) == 0 {
		return TextOutput{}, ErrInspectionRequired
	}
	if input.MaxOutputTokens != 0 && g.Mode == "chatgpt" {
		return TextOutput{}, ErrTokenCapUnsupported
	}
	p := c.policy()
	if a := input.Agent; a != nil {
		if slices.ContainsFunc(a.Tools, workspace.IsTool) {
			w, err := p.workspaceGrant(g, name, a.Tools)
			if err != nil {
				return TextOutput{}, err
			}
			if w.ID != a.Workspace {
				return TextOutput{}, ErrBinding
			}
		} else if a.Workspace != "" {
			return TextOutput{}, ErrBinding
		}
		if err := inspectAgent(g.Inspection, a); err != nil {
			return TextOutput{}, err
		}
	}
	turn, err := prepareTurn(g, input)
	if err != nil {
		return TextOutput{}, err
	}
	a, bearer, err := s.resolveBound(ctx, root, p, account, g, name, input.Binding)
	if err != nil {
		return TextOutput{}, err
	}
	if g.Mode == "chatgpt" {
		token, identity, err := s.chatGPTToken(ctx, root, p, account, g)
		if current := checkCurrent(root, p, account, g); current != nil {
			return TextOutput{}, current
		}
		if err != nil {
			return TextOutput{}, err
		}
		if identity != a.Identity || token != bearer {
			return TextOutput{}, ErrBinding
		}
	}
	var onDelta func(context.Context, string)
	if input.Chat {
		onDelta = input.OnDelta
	}
	text, err := s.respond(ctx, g, bearer, turn, input.MaxOutputTokens, func() error {
		return checkCurrent(root, p, account, g)
	}, onDelta)
	return TextOutput{Text: text}, err
}

// Inspect raw values as well as the assembled prompt. JSON quoting can hide
// delimiters or bypass anchored rules.
func inspectAgent(inspection inspectionPolicy, a *AgentContext) error {
	if inspection.matches(a.Goal) {
		return ErrSensitiveInput
	}
	for _, o := range a.History {
		if inspection.matches(o.Input) || inspection.matches(o.Result) ||
			(o.Feedback != "" && inspection.matches(o.Feedback)) {
			return ErrSensitiveInput
		}
		switch {
		case o.Tool == "edit_file":
			path, old, replacement, ok := workspace.EditFields(o.Input)
			if !ok {
				return errContractInput
			}
			if inspection.matches(path) || inspection.matches(old) || inspection.matches(replacement) {
				return ErrSensitiveInput
			}
		case workspace.IsTool(o.Tool) && !workspace.ValidInput(o.Tool, o.Input):
			return errContractInput
		}
	}
	return nil
}

func prepareTurn(g grant, input TextRequest) (turnRequest, error) {
	messages := []string{input.Prompt}
	if input.Chat {
		messages = plan.ChatMessages(input.Prompt)
		if messages == nil {
			return turnRequest{}, errContractInput
		}
	}
	r := turnRequest{
		Model: input.Model, Input: make([]turnInput, len(messages)),
		Stream: g.Mode == "chatgpt" || input.Chat && input.OnDelta != nil,
	}
	for i, text := range messages {
		input.Prompt = text
		prompt, err := prepareMessage(g, input)
		if err != nil {
			return turnRequest{}, err
		}
		role := "user"
		if i%2 != 0 {
			role = "assistant"
		}
		r.Input[i] = turnInput{Role: role, Content: prompt}
	}
	if g.Mode != "chatgpt" {
		r.MaxOutputTokens = input.MaxOutputTokens
		if r.MaxOutputTokens == 0 {
			r.MaxOutputTokens = maxOutputTokens
		}
	}
	return r, nil
}

func prepareMessage(g grant, input TextRequest) (string, error) {
	// Legacy inspection is a denial on the original values; redaction cannot
	// weaken it. Check the final semantic prompt again if governance changes it.
	if g.Inspection.matches(input.Model) || g.Inspection.matches(input.Prompt) {
		return "", ErrSensitiveInput
	}
	return g.governance.prepare(input, g.Inspection)
}

// Endpoint is shared by the approval previews and the actual POST.
func Endpoint(mode, base string) string {
	switch mode {
	case "anthropic":
		return strings.TrimSuffix(base, "/v1") + "/v1/messages"
	case "custom":
		return base + "/chat/completions"
	}
	return base + "/responses"
}

func (s service) respond(ctx context.Context, g grant, bearer string, r turnRequest, configuredCap int, check func() error, onDelta func(context.Context, string)) (string, error) {
	var payload any = r
	if g.Mode == "custom" || g.Mode == "anthropic" {
		payload = completionRequest{Model: r.Model, Messages: r.Input, Stream: r.Stream, MaxTokens: r.MaxOutputTokens}
	}
	body, err := json.Marshal(payload)
	if err != nil || ctx.Err() != nil {
		return "", ErrUnavailable
	}
	if err := check(); err != nil {
		return "", err
	}
	accept := "application/json"
	chatgpt := g.Mode == "chatgpt"
	if chatgpt {
		accept = "text/event-stream"
	} else if r.Stream {
		accept = "text/event-stream, application/json"
	}
	res, err := s.exchange(ctx, http.MethodPost, Endpoint(g.Mode, g.URL), g.Mode, bearer, body, accept)
	if err != nil {
		return "", ErrUncertain
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		if err := admissionError(res, chatgpt); err != nil {
			return "", err
		}
		return "", ErrUncertain
	}
	if r.Stream {
		contentType, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
		if chatgpt || contentType == "text/event-stream" {
			if g.Mode == "anthropic" {
				return readAnthropicStream(ctx, res.Body, configuredCap, onDelta)
			}
			if g.Mode == "custom" {
				return readCompletionStream(ctx, res.Body, configuredCap, onDelta)
			}
			return readStream(ctx, res.Body, configuredCap, onDelta)
		}
	}
	if g.Mode == "anthropic" {
		return readAnthropicMessage(res.Body, configuredCap)
	}
	if g.Mode == "custom" {
		return readCompletion(res.Body, configuredCap)
	}
	return readResponse(res.Body, configuredCap)
}

type wireError struct {
	Code string `json:"code"`
}

func admissionError(res *http.Response, chatgpt bool) error {
	if chatgpt && res.StatusCode >= 400 && res.StatusCode <= 599 {
		var envelope struct {
			Error wireError `json:"error"`
		}
		if readJSON(res.Body, 16<<10, &envelope) == nil {
			if reason := chatGPTFailure(envelope.Error.Code); reason != nil {
				return reason
			}
		}
	}
	switch res.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrAuth
	case http.StatusTooManyRequests:
		return ErrLimit
	}
	if res.StatusCode >= 400 && res.StatusCode < 500 && res.StatusCode != http.StatusRequestTimeout {
		return ErrUnavailable
	}
	return nil
}

func chatGPTFailure(code string) error {
	switch code {
	case "subscription_sharing_usage_limit_exceeded":
		return fmt.Errorf("%w: ChatGPT plan usage limit reached; see https://chatgpt.com/settings/usage", ErrLimit)
	case "subscription_sharing_usage_unavailable", "subscription_sharing_user_unavailable":
		return fmt.Errorf("%w: ChatGPT plan usage is temporarily unavailable", ErrUnavailable)
	case "subscription_sharing_user_not_eligible":
		return fmt.Errorf("%w: ChatGPT plan usage is not available for this account or workspace", ErrAuth)
	case "subscription_sharing_unsupported_capability", "subscription_sharing_route_not_supported":
		return fmt.Errorf("%w: ChatGPT plan usage does not support this model request", ErrNotAllowed)
	case "subscription_sharing_invalid_user", "chatpass_v2_scope_not_authorized", "chatpass_v2_invalid_authorization_context":
		return ErrAuth
	}
	return nil
}

func checkOutputTokens(raw jsontext.Value, configuredCap int) error {
	if configuredCap == 0 || raw == nil {
		return nil
	}
	var usage struct {
		OutputTokens *int `json:"output_tokens"`
	}
	if err := json.Unmarshal(raw, &usage); err != nil || usage.OutputTokens != nil && *usage.OutputTokens < 0 {
		return ErrUncertain
	}
	if usage.OutputTokens != nil && *usage.OutputTokens > configuredCap {
		return fmt.Errorf("%w: provider reported output above the configured token cap", ErrUncertain)
	}
	return nil
}

func readResponse(body io.Reader, configuredCap int) (string, error) {
	var result struct {
		Status string         `json:"status"`
		Usage  jsontext.Value `json:"usage"`
		Output []struct {
			Type    string `json:"type"`
			Role    string `json:"role"`
			Content []struct {
				Type string  `json:"type"`
				Text *string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := readJSON(body, maxResponseBytes, &result); errors.Is(err, ErrOutputLimit) {
		return "", outputLimit()
	} else if err != nil || result.Status != "completed" {
		return "", ErrUncertain
	}
	if err := checkOutputTokens(result.Usage, configuredCap); err != nil {
		return "", err
	}
	var text strings.Builder
	for _, item := range result.Output {
		if item.Type != "message" || item.Role != "assistant" {
			continue
		}
		for _, part := range item.Content {
			if part.Type != "output_text" {
				continue
			}
			if part.Text == nil {
				return "", ErrUncertain
			}
			if len(*part.Text) > MaxOutputBytes-text.Len() {
				return "", outputLimit()
			}
			text.WriteString(*part.Text)
		}
	}
	return completed(&text)
}

// A stream is complete only when the protocol handler sees a terminal event.
func scanEvents(body io.Reader, handle func([]byte) (bool, error)) error {
	limit := &io.LimitedReader{R: body, N: maxResponseBytes}
	lines := bufio.NewScanner(limit)
	lines.Buffer(nil, maxEventBytes)
	var data bytes.Buffer
	first := true
	for lines.Scan() {
		line := lines.Bytes()
		if first {
			line = bytes.TrimPrefix(line, []byte("\ufeff"))
			first = false
		}
		if len(line) != 0 {
			key, value, _ := bytes.Cut(line, []byte(":"))
			if !bytes.Equal(key, []byte("data")) {
				continue
			}
			value = bytes.TrimPrefix(value, []byte(" "))
			if len(value)+1 > maxEventBytes-data.Len() {
				return outputLimit()
			}
			data.Write(value)
			data.WriteByte('\n')
			continue
		}
		if data.Len() == 0 {
			continue
		}
		done, err := handle(data.Bytes())
		if done || err != nil {
			return err
		}
		data.Reset()
	}
	if limit.N == 0 || errors.Is(lines.Err(), bufio.ErrTooLong) {
		return outputLimit()
	}
	return ErrUncertain
}

func appendDelta(ctx context.Context, text *strings.Builder, delta string, onDelta func(context.Context, string)) error {
	if len(delta) > MaxOutputBytes-text.Len() {
		return outputLimit()
	}
	text.WriteString(delta)
	if onDelta != nil && delta != "" && ctx.Err() == nil {
		onDelta(ctx, delta)
	}
	return nil
}

func readStream(ctx context.Context, body io.Reader, configuredCap int, onDelta func(context.Context, string)) (string, error) {
	var text strings.Builder
	err := scanEvents(body, func(data []byte) (bool, error) {
		var event struct {
			Type     string    `json:"type"`
			Delta    *string   `json:"delta"`
			Code     string    `json:"code"`
			Error    wireError `json:"error"`
			Response struct {
				Status string         `json:"status"`
				Error  wireError      `json:"error"`
				Usage  jsontext.Value `json:"usage"`
			} `json:"response"`
		}
		if json.Unmarshal(data, &event) != nil || event.Type == "" {
			return false, ErrUncertain
		}
		switch event.Type {
		case "response.output_text.delta":
			if event.Delta == nil {
				return false, ErrUncertain
			}
			return false, appendDelta(ctx, &text, *event.Delta, onDelta)
		case "response.completed":
			if event.Response.Status != "" && event.Response.Status != "completed" {
				return false, ErrUncertain
			}
			return true, checkOutputTokens(event.Response.Usage, configuredCap)
		case "response.incomplete":
			return false, fmt.Errorf("%w: provider reported incomplete output", ErrUncertain)
		case "response.failed", "error":
			for _, code := range [...]string{event.Response.Error.Code, event.Error.Code, event.Code} {
				if reason := chatGPTFailure(code); reason != nil {
					return false, fmt.Errorf("%w: %w", ErrUncertain, reason)
				}
			}
			return false, fmt.Errorf("%w: provider reported a stream failure", ErrUncertain)
		}
		return false, nil
	})
	if err != nil {
		return "", err
	}
	return completed(&text)
}

func outputLimit() error { return fmt.Errorf("%w: %w", ErrUncertain, ErrOutputLimit) }

func completed(text *strings.Builder) (string, error) {
	if text.Len() == 0 {
		return "", fmt.Errorf("%w: provider returned no text", ErrUncertain)
	}
	return text.String(), nil
}
