// Package model discovers and uses explicitly granted model accounts.
package model

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"tuktuk/internal/agent"
	"tuktuk/internal/deployment"
	"tuktuk/internal/plan"
	"tuktuk/internal/siwc"
	"tuktuk/internal/workspace"
)

const (
	MaxOutputBytes = 16 << 10
	catalogTimeout = 4 * time.Second
	listTimeout    = 10 * time.Second
	inferTimeout   = 60 * time.Second
)

var (
	ErrConfig      = errors.New("models.json is unreadable or invalid")
	ErrNotFound    = errors.New("model account not found")
	ErrDisabled    = errors.New("model account is disabled by deployment policy")
	ErrNotChatGPT  = errors.New("model account is not configured for ChatGPT sign-in")
	ErrUnavailable = errors.New("model account is unavailable")
	ErrAuth        = errors.New("model account authorization or consent is unavailable")
	ErrLimit       = errors.New("model provider usage or rate limit reached")
	ErrOutputLimit = errors.New("model output exceeded the byte limit")
	ErrNotAllowed  = errors.New("model is not granted for this account")
	ErrBinding     = errors.New("model approval changed; refresh and approve again")
	// ErrUncertain means the provider may have processed a dispatched POST.
	ErrUncertain  = errors.New("model request was not confirmed; usage may have been charged")
	ErrRevocation = siwc.ErrRevocationUnconfirmed
)

var (
	ErrInspectionRequired = errors.New("model account requires configured PII inspection")
	ErrSensitiveInput     = errors.New("model input was blocked by PII inspection")
)

// Account is the public, credential-free preview of a configured model account.
type Account struct {
	Account    string                     `json:"account"`
	Mode       string                     `json:"mode"`
	Identity   string                     `json:"identity"`
	URL        string                     `json:"url"`
	Models     []string                   `json:"models"`
	Binding    string                     `json:"binding"`
	Status     string                     `json:"status"`
	Labels     map[string]string          `json:"labels,omitempty"`
	Workspaces map[string]workspace.Grant `json:"workspaces,omitempty"`
}

type service struct {
	transport http.RoundTripper
	token     func(context.Context, *os.Root, string, func() bool) (string, string, error)
}

var providers = service{transport: newTransport(), token: siwc.Token}

// List discovers the current allowlisted models for each configured account.
func List(ctx context.Context, root *os.Root) ([]Account, error) { return providers.list(ctx, root) }

func (s service) list(ctx context.Context, root *os.Root) ([]Account, error) {
	c, err := load(root)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	list := make([]Account, 0, len(c.Accounts))
	names := make([]string, 0, len(c.Accounts))
	for name := range c.Accounts {
		names = append(names, name)
	}
	slices.Sort(names)
	p := c.policy()
	for _, name := range names {
		g := c.Accounts[name]
		a, _, err := s.resolve(ctx, root, p, name, g)
		if err == nil && len(g.Workspaces) != 0 {
			a.Workspaces = p.visibleWorkspaces(g, a.Models)
		}
		list = append(list, a)
	}
	return list, nil
}

// Login starts the account's own ChatGPT authorization flow.
func Login(root *os.Root, account string) (string, error) {
	p, g, err := chatGPTGrant(root, account)
	if err != nil {
		return "", err
	}
	authURL, err := siwc.Begin(root, account, policyGuard(root, p, account, g))
	if err != nil {
		return "", ErrUnavailable
	}
	return authURL, nil
}

// Logout removes the selected account's ChatGPT session.
func Logout(root *os.Root, account string) error {
	p, g, err := chatGPTGrant(root, account)
	if err != nil {
		return err
	}
	if err := siwc.Logout(root, account, policyGuard(root, p, account, g)); err != nil {
		if errors.Is(err, ErrRevocation) {
			return ErrRevocation
		}
		return ErrUnavailable
	}
	return nil
}

func chatGPTGrant(root *os.Root, account string) (accountPolicy, grant, error) {
	c, err := load(root)
	if err != nil {
		return accountPolicy{}, grant{}, err
	}
	g, err := c.allowed(account)
	if err == nil && g.Mode != "chatgpt" {
		return accountPolicy{}, grant{}, ErrNotChatGPT
	}
	return c.policy(), g, err
}

// ValidBinding reports whether a supplied binding has the service's opaque format.
func ValidBinding(binding string) bool {
	if len(binding) != sha256.Size*2 {
		return false
	}
	for i := range len(binding) {
		c := binding[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Infer rechecks authorization and discovery before sending one static turn.
func Infer(ctx context.Context, root *os.Root, account, name, prompt, binding string) (string, error) {
	return providers.infer(ctx, root, account, name, prompt, binding)
}

func (s service) infer(ctx context.Context, root *os.Root, account, name, prompt, binding string) (string, error) {
	return s.inferTurn(ctx, root, account, name, prompt, binding, "", nil, nil, "")
}

// InferAgent rechecks workspace authority and inspects the prompt and raw text.
// JSON quoting can otherwise hide delimiters or bypass anchored patterns.
func InferAgent(ctx context.Context, root *os.Root, account, name, prompt, binding, goal string, history []agent.Observation, tools []string, workspaceID string) (string, error) {
	return providers.inferTurn(ctx, root, account, name, prompt, binding, goal, history, tools, workspaceID)
}

func (s service) inferTurn(ctx context.Context, root *os.Root, account, name, prompt, binding, goal string, history []agent.Observation, tools []string, workspaceID string) (string, error) {
	if !ValidBinding(binding) {
		return "", ErrBinding
	}
	if len(prompt) > plan.MaxModelPromptBytes || !utf8.ValidString(prompt) || strings.TrimSpace(prompt) == "" {
		return "", errors.New("invalid model prompt")
	}
	ctx, cancel := context.WithTimeout(ctx, inferTimeout)
	defer cancel()
	c, err := load(root)
	if err != nil {
		return "", err
	}
	g, err := c.allowed(account)
	if err != nil {
		return "", err
	}
	if !g.allows(name) {
		return "", ErrNotAllowed
	}
	p := c.policy()
	if slices.ContainsFunc(tools, workspace.IsTool) {
		w, err := p.workspaceGrant(g, name, tools)
		if err != nil {
			return "", err
		}
		if w.ID != workspaceID {
			return "", ErrBinding
		}
	}
	if goal != "" && g.Inspection.matches(goal) {
		return "", ErrSensitiveInput
	}
	for _, observation := range history {
		if workspace.IsTool(observation.Tool) && !slices.Contains(tools, observation.Tool) {
			return "", ErrNotAllowed
		}
		if g.Inspection.matches(observation.Input) || g.Inspection.matches(observation.Result) ||
			(observation.Feedback != "" && g.Inspection.matches(observation.Feedback)) {
			return "", ErrSensitiveInput
		}
		if observation.Tool == "edit_file" && len(g.Inspection) != 0 {
			path, old, replacement, ok := workspace.EditFields(observation.Input)
			if !ok {
				return "", errors.New("invalid agent edit observation")
			}
			if g.Inspection.matches(path) || g.Inspection.matches(old) || g.Inspection.matches(replacement) {
				return "", ErrSensitiveInput
			}
		}
	}
	turn, err := prepareTurn(g, name, prompt)
	if err != nil {
		return "", err
	}
	a, bearer, err := s.resolveBound(ctx, root, p, account, g, name, binding)
	if err != nil {
		return "", err
	}
	if g.Mode == "chatgpt" {
		token, identity, err := s.chatGPTToken(ctx, root, p, account, g)
		if current := checkCurrent(root, p, account, g); current != nil {
			return "", current
		}
		if err != nil {
			return "", err
		}
		if identity != a.Identity || token != bearer {
			return "", ErrBinding
		}
	}
	return s.respond(ctx, g, bearer, turn)
}

func checkCurrent(root *os.Root, p accountPolicy, account string, g grant) error {
	current, err := load(root)
	if err != nil {
		return err
	}
	now, err := current.allowed(account)
	if err != nil {
		return err
	}
	if !p.same(current.policy(), g) || !g.same(now) {
		return ErrBinding
	}
	return nil
}

func policyGuard(root *os.Root, p accountPolicy, account string, g grant) func() bool {
	return func() bool { return checkCurrent(root, p, account, g) == nil }
}

func (s service) chatGPTToken(ctx context.Context, root *os.Root, p accountPolicy, account string, g grant) (string, string, error) {
	token, identity, err := s.token(ctx, root, account, policyGuard(root, p, account, g))
	switch {
	case errors.Is(err, siwc.ErrSignInRequired):
		return "", "", fmt.Errorf("%w: %w", ErrAuth, siwc.ErrSignInRequired)
	case errors.Is(err, siwc.ErrConsentRequired):
		return "", identity, fmt.Errorf("%w: %w", ErrAuth, siwc.ErrConsentRequired)
	case err != nil || !validBearer(token) || identity == "":
		return "", "", ErrUnavailable
	}
	return token, identity, nil
}

func (s service) resolveBound(ctx context.Context, root *os.Root, p accountPolicy, account string, g grant, name, binding string) (Account, string, error) {
	a, bearer, err := s.resolve(ctx, root, p, account, g)
	switch {
	case err != nil:
		return Account{}, "", err
	case !slices.Contains(a.Models, name):
		return Account{}, "", ErrNotAllowed
	case binding != a.Binding:
		return Account{}, "", ErrBinding
	case ctx.Err() != nil:
		return Account{}, "", ErrUnavailable
	}
	return a, bearer, nil
}

func (s service) resolve(ctx context.Context, root *os.Root, p accountPolicy, account string, g grant) (Account, string, error) {
	a := Account{Account: account, Mode: g.Mode, URL: g.URL, Models: []string{}, Status: "unavailable"}
	if err := p.checkGrant(g); err != nil {
		a.Status = "disabled"
		return a, "", err
	}
	if ctx.Err() != nil {
		return a, "", ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	check := func() error {
		err := checkCurrent(root, p, account, g)
		if errors.Is(err, ErrDisabled) || errors.Is(err, ErrInspectionRequired) {
			a.Status, a.Identity = "disabled", ""
		}
		return err
	}
	if err := check(); err != nil {
		return a, "", err
	}
	var bearer string
	switch g.Mode {
	case "local":
		a.Identity = "local"
	case "api":
		key, err := bindingKey(root)
		if err != nil {
			return a, "", err
		}
		mac := hmac.New(sha256.New, key)
		io.WriteString(mac, g.Key)
		a.Identity = "api-key:" + hex.EncodeToString(mac.Sum(nil))
		bearer = g.Key
	case "chatgpt":
		token, identity, err := s.chatGPTToken(ctx, root, p, account, g)
		if err != nil {
			if current := check(); current != nil {
				return a, "", current
			}
			switch {
			case errors.Is(err, siwc.ErrSignInRequired):
				a.Status = "sign-in-required"
			case errors.Is(err, siwc.ErrConsentRequired):
				a.Status, a.Identity = "consent-required", identity
			}
			return a, "", err
		}
		a.Identity, bearer = identity, token
	}
	if g.Mode != "local" {
		if err := check(); err != nil {
			return a, "", err
		}
	}
	models, labels, err := s.catalog(ctx, g, bearer)
	// Discovery may have been slow. Recheck before publishing the preview
	// or using the provider and credential for the already-inspected turn.
	if current := check(); current != nil {
		return a, "", current
	}
	if err != nil {
		return a, "", err
	}
	if len(models) == 0 {
		a.Status = "no-models"
		return a, "", ErrNotAllowed
	}
	a.Models, a.Labels, a.Status = models, labels, "ready"
	a.Binding = bind(p, g, a)
	return a, bearer, nil
}

func bind(p accountPolicy, g grant, a Account) string {
	h := sha256.New()
	var size [4]byte
	writeSize := func(n int) {
		binary.BigEndian.PutUint32(size[:], uint32(n))
		h.Write(size[:])
	}
	write := func(s string) {
		writeSize(len(s))
		io.WriteString(h, s)
	}
	write("model-binding-v1")
	write(p.configured)
	write(a.Account)
	write(a.Mode)
	write(a.URL)
	write(a.Identity)
	for _, name := range g.Models {
		write(name)
	}
	write("") // No model name is empty; separate grant from live catalog.
	for _, name := range a.Models {
		write(name)
		write(a.Labels[name])
	}
	if p.deployment != deployment.Legacy || len(g.Inspection) != 0 {
		write("") // End of the live catalog; bind the deployment and scanner policy.
		write(string(p.deployment))
		for _, pattern := range g.Inspection {
			write(pattern.String())
		}
	}
	if len(g.Workspaces) != 0 {
		write("") // End of the existing binding.
		write("workspace-grants-v1")
		writeSize(len(g.Workspaces))
		writeList := func(values []string) {
			writeSize(len(values))
			for _, value := range values {
				write(value)
			}
		}
		for _, name := range g.Models {
			w, ok := g.Workspaces[name]
			if !ok {
				continue
			}
			write(name)
			write(w.ID)
			writeList(w.Files)
			writeList(w.Tools)
			if w.Check == nil {
				write("")
				continue
			}
			write(w.Check.Path)
			write(w.Check.SHA256)
			writeList(w.Check.Args)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}
