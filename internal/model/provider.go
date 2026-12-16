package model

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode"
)

const (
	maxResponseBytes = 1 << 20
	maxEventBytes    = 256 << 10
	maxOutputTokens  = 4096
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

func (s service) exchange(ctx context.Context, method, endpoint, bearer string, body []byte, stream bool) (*http.Response, error) {
	var input io.Reader
	if body != nil {
		input = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, input)
	if err != nil {
		return nil, err
	}
	req.GetBody = nil
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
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
	if ctx.Err() != nil {
		return nil, nil, ErrUnavailable
	}
	res, err := s.exchange(ctx, http.MethodGet, g.URL+"/models", bearer, nil, false)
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
		if seen[name] || !g.allows(name) {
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
	Model           string       `json:"model"`
	Input           [1]turnInput `json:"input"`
	Store           bool         `json:"store"`
	Stream          bool         `json:"stream"`
	MaxOutputTokens int          `json:"max_output_tokens,omitzero"`
}

func prepareTurn(g grant, name, prompt string) (turnRequest, error) {
	r := turnRequest{Model: name, Input: [1]turnInput{{Role: "user", Content: prompt}}, Stream: g.Mode == "chatgpt"}
	if !r.Stream {
		r.MaxOutputTokens = maxOutputTokens
	}
	// Scan the final semantic values, not their JSON-escaped representations.
	// Send exactly this one text turn, with no history, files or other inputs.
	if g.Inspection.matches(r.Model) || g.Inspection.matches(r.Input[0].Content) {
		return turnRequest{}, ErrSensitiveInput
	}
	return r, nil
}

func (s service) respond(ctx context.Context, g grant, bearer string, r turnRequest) (string, error) {
	body, err := json.Marshal(r)
	if err != nil || ctx.Err() != nil {
		return "", ErrUnavailable
	}
	res, err := s.exchange(ctx, http.MethodPost, g.URL+"/responses", bearer, body, r.Stream)
	if err != nil {
		return "", ErrUncertain
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		if err := admissionError(res, r.Stream); err != nil {
			return "", err
		}
		return "", ErrUncertain
	}
	if r.Stream {
		return readStream(res.Body)
	}
	return readResponse(res.Body)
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

func readResponse(body io.Reader) (string, error) {
	var result struct {
		Status string `json:"status"`
		Output []struct {
			Type    string `json:"type"`
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := readJSON(body, maxResponseBytes, &result); errors.Is(err, ErrOutputLimit) {
		return "", outputLimit()
	} else if err != nil || result.Status != "completed" {
		return "", ErrUncertain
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
			if len(part.Text) > MaxOutputBytes-text.Len() {
				return "", outputLimit()
			}
			text.WriteString(part.Text)
		}
	}
	return completed(&text)
}

func readStream(body io.Reader) (string, error) {
	limit := &io.LimitedReader{R: body, N: maxResponseBytes}
	lines := bufio.NewScanner(limit)
	lines.Buffer(nil, maxEventBytes)
	var data bytes.Buffer
	var text strings.Builder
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
				return "", outputLimit()
			}
			data.Write(value)
			data.WriteByte('\n')
			continue
		}
		if data.Len() == 0 {
			continue
		}
		var event struct {
			Type     string    `json:"type"`
			Delta    string    `json:"delta"`
			Code     string    `json:"code"`
			Error    wireError `json:"error"`
			Response struct {
				Status string    `json:"status"`
				Error  wireError `json:"error"`
			} `json:"response"`
		}
		if json.Unmarshal(data.Bytes(), &event) != nil || event.Type == "" {
			return "", ErrUncertain
		}
		data.Reset()
		switch event.Type {
		case "response.output_text.delta":
			if len(event.Delta) > MaxOutputBytes-text.Len() {
				return "", outputLimit()
			}
			text.WriteString(event.Delta)
		case "response.completed":
			if event.Response.Status != "" && event.Response.Status != "completed" {
				return "", ErrUncertain
			}
			return completed(&text)
		case "response.incomplete":
			return "", fmt.Errorf("%w: provider reported incomplete output", ErrUncertain)
		case "response.failed", "error":
			for _, code := range [...]string{event.Response.Error.Code, event.Error.Code, event.Code} {
				if reason := chatGPTFailure(code); reason != nil {
					return "", fmt.Errorf("%w: %w", ErrUncertain, reason)
				}
			}
			return "", fmt.Errorf("%w: provider reported a stream failure", ErrUncertain)
		}
	}
	if limit.N == 0 || errors.Is(lines.Err(), bufio.ErrTooLong) {
		return "", outputLimit()
	}
	return "", ErrUncertain
}

func outputLimit() error { return fmt.Errorf("%w: %w", ErrUncertain, ErrOutputLimit) }

func completed(text *strings.Builder) (string, error) {
	if text.Len() == 0 {
		return "", fmt.Errorf("%w: provider returned no text", ErrUncertain)
	}
	return text.String(), nil
}
