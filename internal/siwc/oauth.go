package siwc

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	issuer            = "https://auth.openai.com"
	authorizeEndpoint = issuer + "/api/accounts/authorize"
	tokenEndpoint     = issuer + "/api/accounts/oauth/token"
	jwksEndpoint      = issuer + "/.well-known/jwks.json"
	discoveryEndpoint = issuer + "/.well-known/openid-configuration"
	resource          = "https://api.openai.com/v1"
	dynamicClient     = "dynamic_agent_client"
	directScope       = "chatgpt.tokens.use.direct"
	invokeScope       = "resource.invoke"
	requestedScopes   = "openid profile email offline_access " + invokeScope + " " + directScope
	operationTimeout  = 15 * time.Second
	maxResponse       = 128 << 10
)

var (
	errProvider = errors.New("OpenAI could not complete the ChatGPT authorization request")
	provider    = oauth{http: &http.Client{
		Transport:     &http.Transport{IdleConnTimeout: 30 * time.Second},
		Timeout:       6 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
)

type oauth struct{ http *http.Client }

type tokenReply struct {
	Access    string  `json:"access_token"`
	Refresh   string  `json:"refresh_token"`
	IDToken   string  `json:"id_token"`
	Type      string  `json:"token_type"`
	ExpiresIn int64   `json:"expires_in"`
	Scope     *string `json:"scope"`
}

func (s session) allowsInference() bool {
	return slices.Contains(s.Scopes, directScope) && slices.Contains(s.Scopes, invokeScope)
}

func (s *session) update(t tokenReply, now time.Time) error {
	const maxSeconds = int64((1<<63 - 1) / time.Second)
	if t.Scope != nil {
		s.Scopes = strings.Fields(*t.Scope)
	}
	// An identity-only grant can legitimately lack both bearer and refresh tokens.
	if t.Access != "" && (!bearer(t.Access) || !strings.EqualFold(t.Type, "Bearer") ||
		t.ExpiresIn <= 0 || t.ExpiresIn > maxSeconds) ||
		(s.allowsInference() && (t.Access == "" || t.Refresh == "")) {
		return errProvider
	}
	s.Access, s.Refresh, s.ExpiresAt = t.Access, t.Refresh, 0
	if t.Access != "" {
		s.ExpiresAt = now.Unix() + t.ExpiresIn
	}
	return nil
}

func bearer(token string) bool {
	body := strings.TrimRight(token, "=")
	if body == "" {
		return false
	}
	for _, c := range body {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			c == '-' || c == '_' || c == '.' || c == '~' || c == '+' || c == '/') {
			return false
		}
	}
	return true
}

func issuedClient(id string) bool {
	if len(id) == 0 || len(id) > 256 || id == dynamicClient {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// request never forwards provider content or transport errors to callers of siwc.
func (o oauth) request(ctx context.Context, endpoint string, form url.Values) ([]byte, int, error) {
	var body io.Reader
	method := http.MethodGet
	if form != nil {
		method, body = http.MethodPost, strings.NewReader(form.Encode())
	}
	r, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, 0, errProvider
	}
	r.Header.Set("Accept", "application/json")
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := o.http.Do(r)
	if err != nil {
		return nil, 0, errProvider
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil {
		return nil, 0, errProvider
	}
	if len(b) > maxResponse {
		return nil, res.StatusCode, errProvider
	}
	return b, res.StatusCode, nil
}

func (o oauth) tokens(ctx context.Context, form url.Values) (tokenReply, string, error) {
	b, status, err := o.request(ctx, tokenEndpoint, form)
	if err != nil {
		return tokenReply{}, "", err
	}
	if status != http.StatusOK {
		var failure struct {
			Code string `json:"error"`
		}
		if status >= 400 && status < 500 && json.Unmarshal(b, &failure) == nil {
			return tokenReply{}, failure.Code, errProvider
		}
		return tokenReply{}, "", errProvider
	}
	var t tokenReply
	if json.Unmarshal(b, &t) != nil {
		return tokenReply{}, "", errProvider
	}
	return t, "", nil
}

func (o oauth) revoke(ctx context.Context, s session, allowed func() bool) bool {
	b, err := o.revocationRequest(ctx, discoveryEndpoint, nil, allowed)
	var metadata struct {
		Issuer     string `json:"issuer"`
		Revocation string `json:"revocation_endpoint"`
	}
	if err != nil || json.Unmarshal(b, &metadata) != nil || metadata.Issuer != issuer {
		return false
	}
	u, err := url.Parse(metadata.Revocation)
	if err != nil || u.Scheme != "https" || u.Host != "auth.openai.com" || u.User != nil ||
		u.Path == "" || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery {
		return false
	}
	form := url.Values{
		"client_id": {s.ClientID}, "token": {s.Refresh}, "token_type_hint": {"refresh_token"},
	}
	b, err = o.revocationRequest(ctx, u.String(), form, allowed)
	return err == nil && len(b) == 0
}

func (o oauth) revocationRequest(ctx context.Context, endpoint string, form url.Values, allowed func() bool) ([]byte, error) {
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, errProvider
			case <-time.After(time.Duration(1<<uint(attempt-1)) * 100 * time.Millisecond):
			}
		}
		if allowed != nil && !allowed() {
			return nil, errProvider
		}
		b, status, err := o.request(ctx, endpoint, form)
		if err == nil && status == http.StatusOK {
			return b, nil
		}
		if status != 0 && status < 500 {
			return nil, errProvider
		}
	}
	return nil, errProvider
}
