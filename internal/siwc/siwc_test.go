package siwc

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

var testKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

func permit() bool { return true }
func deny() bool   { return false }

func encode(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type fixture struct {
	*testing.T
	root *os.Root
	oauth
	key           *rsa.PrivateKey
	tokens        atomic.Pointer[func(http.ResponseWriter, *http.Request)]
	revoke        func(http.ResponseWriter, *http.Request)
	revocationURL string
	exchanges     atomic.Int32
}

func fixtureFor(t *testing.T) *fixture {
	t.Helper()
	key, err := testKey()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	f := &fixture{T: t, root: root, key: key, revocationURL: issuer + "/revoke"}
	b64 := base64.RawURLEncoding
	jwks := encode(t, map[string]any{"keys": []jwk{{
		ID: "provider-key", Type: "RSA", Algorithm: "RS256", Use: "sig", Operations: []string{"verify"},
		Modulus: b64.EncodeToString(key.N.Bytes()), Exponent: b64.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
	}}})
	f.oauth.http = &http.Client{
		Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			switch r.URL.String() {
			case tokenEndpoint:
				f.exchanges.Add(1)
				if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
					r.ParseForm() != nil || r.PostForm.Get("resource") != resource || r.PostForm.Has("client_secret") {
					t.Errorf("invalid token request: %v", r.PostForm)
				}
				respond := f.tokens.Load()
				if respond == nil {
					t.Error("unexpected token request")
					return nil, errors.New("no fixture token response")
				}
				(*respond)(w, r)
			case jwksEndpoint:
				w.Write(jwks)
			case discoveryEndpoint:
				fmt.Fprintf(w, `{"issuer":%q,"revocation_endpoint":%q}`, issuer, f.revocationURL)
			case issuer + "/revoke":
				if f.revoke == nil {
					t.Error("unexpected revocation request")
					return nil, errors.New("no fixture revocation response")
				}
				f.revoke(w, r)
			default:
				t.Errorf("unexpected OpenAI endpoint: %s", r.URL)
				return nil, errors.New("invalid fixture endpoint")
			}
			return w.Result(), nil
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return f
}

func (f *fixture) start(account string, guard func() bool) url.Values {
	f.Helper()
	auth, err := f.begin(context.Background(), f.root, account, guard, nil)
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { f.logout(f.root, account, deny) })
	u, err := url.Parse(auth)
	if err != nil || u.Scheme != "https" || u.Host != "auth.openai.com" || u.Path != "/api/accounts/authorize" {
		f.Fatalf("invalid sign-in endpoint: %q, %v", auth, err)
	}
	q := u.Query()
	redirect, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || redirect.Scheme != "http" || redirect.Hostname() != "127.0.0.1" || redirect.Port() == "" || redirect.Path != callbackPath ||
		q.Get("response_type") != "code" || q.Get("resource") != resource || q.Get("scope") != requestedScopes ||
		q.Get("state") == "" || q.Get("nonce") == "" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" ||
		!validHost.MatchString(q.Get("ext_agent_host_id")) || q.Has("id_token_hint") {
		f.Fatalf("invalid authorization parameters: %v", q)
	}
	return q
}

var loopbackHTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 3 * time.Second}

func (f *fixture) callback(q, response url.Values, status int) string {
	f.Helper()
	if !response.Has("state") {
		response.Set("state", q.Get("state"))
	}
	r, err := loopbackHTTP.Get(q.Get("redirect_uri") + "?" + response.Encode())
	if err != nil {
		f.Fatal(err)
	}
	defer r.Body.Close()
	body, err := io.ReadAll(r.Body)
	if r.StatusCode != status || err != nil || r.Header.Get("Cache-Control") != "no-store" || r.Header.Get("Referrer-Policy") != "no-referrer" {
		f.Fatalf("callback: got %d %q (%v), want %d", r.StatusCode, body, err, status)
	}
	return string(body)
}

func (f *fixture) claims(audience, subject, nonce string) map[string]any {
	now := time.Now().Unix()
	return map[string]any{"iss": issuer, "aud": []string{audience}, "sub": subject, "nonce": nonce, "iat": now, "exp": now + 3600, "email": "same@example.test"}
}

func (f *fixture) sign(c map[string]any) string {
	f.Helper()
	b64 := base64.RawURLEncoding
	signing := b64.EncodeToString([]byte(`{"alg":"RS256","kid":"provider-key"}`)) + "." + b64.EncodeToString(encode(f.T, c))
	digest := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, digest[:])
	if err != nil {
		f.Fatal(err)
	}
	return signing + "." + b64.EncodeToString(sig)
}

func (f *fixture) respond(handler func(http.ResponseWriter, *http.Request)) {
	f.tokens.Store(&handler)
}

func (f *fixture) grant(q url.Values, clientID string, token tokenReply) {
	b := encode(f.T, token)
	f.respond(func(w http.ResponseWriter, r *http.Request) {
		p := r.PostForm
		h := sha256.Sum256([]byte(p.Get("code_verifier")))
		if p.Get("grant_type") != "authorization_code" || p.Get("code") != "reply-code" || p.Get("client_id") != clientID ||
			p.Get("redirect_uri") != q.Get("redirect_uri") || base64.RawURLEncoding.EncodeToString(h[:]) != q.Get("code_challenge") ||
			p.Has("scope") || len(p.Get("code_verifier")) < 43 {
			f.Errorf("authorization exchange does not match the attempt: %v", p)
		}
		w.Write(b)
	})
}

func (f *fixture) register(account, clientID, subject string, expiry int64) (url.Values, string) {
	f.Helper()
	q := f.start(account, permit)
	idToken := f.sign(f.claims(clientID, subject, q.Get("nonce")))
	scope := requestedScopes
	f.grant(q, clientID, tokenReply{Access: "access-" + clientID, Refresh: "refresh-" + clientID, IDToken: idToken, Type: "Bearer", ExpiresIn: expiry, Scope: &scope})
	f.callback(q, url.Values{"client_id": {clientID}, "code": {"reply-code"}}, http.StatusOK)
	return q, idToken
}

func (f *fixture) session(account string) session {
	f.Helper()
	dir, err := accountDir(f.root, account, false)
	if err != nil {
		f.Fatal(err)
	}
	defer dir.Close()
	s, err := load(dir)
	if err != nil {
		f.Fatal(err)
	}
	return s
}

func TestRegistrationIsolationAndReauthorization(t *testing.T) {
	f := fixtureFor(t)
	first, _ := f.register("host-id", "oaiapp_first", "shared-subject", 3600)
	second, _ := f.register("secondary", "oaiapp_second", "shared-subject", 3600)
	if first.Get("client_id") != dynamicClient || first.Get("agent_name_hint") != "TukTuk" || first.Get("ext_agent_host_id") != second.Get("ext_agent_host_id") {
		t.Fatal("incorrect registration or host identity changed between accounts")
	}
	for _, path := range []string{"siwc/host-id", "siwc/accounts/host-id/session.json", "siwc/accounts/secondary/session.json"} {
		st, err := f.root.Stat(path)
		if err != nil || st.Mode() != 0600 {
			t.Fatalf("%s is not an owner-only regular file: %v, %v", path, st, err)
		}
	}
	root, err := os.OpenRoot(f.root.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	token, identity, err := f.token(t.Context(), root, "host-id", permit)
	_, other, otherErr := f.token(t.Context(), root, "secondary", permit)
	if err != nil || otherErr != nil || token != "access-oaiapp_first" || identity == "" || identity == other || strings.Contains(identity, "subject") {
		t.Fatalf("persisted registrations unresolved or not separated: %q, %q, %v, %v", identity, other, err, otherErr)
	}
	q := f.start("host-id", permit)
	if q.Get("client_id") != "oaiapp_first" || q.Has("agent_name_hint") || q.Has("prompt") || q.Get("ext_agent_host_id") != first.Get("ext_agent_host_id") ||
		q.Get("nonce") == first.Get("nonce") || q.Get("state") == first.Get("state") || q.Get("code_challenge") == first.Get("code_challenge") {
		t.Fatalf("reauthorization did not preserve the registration with fresh challenge values: %v", q)
	}
	scope := requestedScopes
	f.grant(q, "oaiapp_first", tokenReply{Access: "unrelated-access", Refresh: "unrelated-refresh", IDToken: f.sign(f.claims("oaiapp_first", "wrong-subject", q.Get("nonce"))), Type: "Bearer", ExpiresIn: 3600, Scope: &scope})
	f.callback(q, url.Values{"code": {"reply-code"}}, http.StatusBadRequest)
	after, same, err := f.token(t.Context(), root, "host-id", permit)
	if err != nil || same != identity || after != token {
		t.Fatalf("wrong verified subject replaced the existing session: %v", err)
	}
	q = f.start("host-id", permit)
	f.grant(q, "oaiapp_first", tokenReply{Access: "updated-access", Refresh: "updated-refresh", IDToken: f.sign(f.claims("oaiapp_first", "shared-subject", q.Get("nonce"))), Type: "Bearer", ExpiresIn: 3600, Scope: &scope})
	f.callback(q, url.Values{"code": {"reply-code"}}, http.StatusOK)
	after, same, err = f.token(t.Context(), root, "host-id", permit)
	if err != nil || same != identity || after != "updated-access" {
		t.Fatalf("returning sign-in did not preserve identity: %v", err)
	}
}

func TestCallbackValidationAndLifecycle(t *testing.T) {
	f := fixtureFor(t)
	q := f.start("lab", permit)
	first := q
	q = f.start("lab", permit)
	closed := func(a url.Values) {
		t.Helper()
		u, _ := url.Parse(a.Get("redirect_uri"))
		if c, err := net.DialTimeout("tcp4", u.Host, time.Second); err == nil {
			c.Close()
			t.Fatal("old callback listener still accepting connections")
		}
	}
	closed(first)
	f.callback(q, url.Values{"state": {"wrong"}, "client_id": {"issued"}, "code": {"reply-code"}}, http.StatusBadRequest)
	f.callback(q, url.Values{"state": {q.Get("state"), q.Get("state")}, "code": {"reply-code"}}, http.StatusBadRequest)
	body := f.callback(q, url.Values{"error": {"access_denied"}, "error_description": {"secret-provider-text"}, "code": {"reply-code"}}, http.StatusBadRequest)
	if f.exchanges.Load() != 0 || strings.Contains(body, "secret-provider-text") {
		t.Fatal("invalid callback was redeemed or provider details were reflected")
	}
	q = f.start("lab", permit)
	if err := f.logout(f.root, "lab", permit); err != nil {
		t.Fatal(err)
	}
	closed(q)
	if f.session("lab").Pending != "" {
		t.Fatal("logout retained pending authorization")
	}
	var allowed atomic.Bool
	allowed.Store(true)
	q = f.start("lab", allowed.Load)
	allowed.Store(false)
	f.callback(q, url.Values{"client_id": {"oaiapp_lab"}, "code": {"reply-code"}}, http.StatusBadRequest)
	if f.exchanges.Load() != 0 {
		t.Fatal("policy disabled during a pending attempt did not prevent the exchange")
	}
}

func TestIDTokenAndPlanConsent(t *testing.T) {
	for name, alter := range map[string]func(map[string]any){
		"wrong issuer":      func(c map[string]any) { c["iss"] = "https://elsewhere.invalid" },
		"wrong audience":    func(c map[string]any) { c["aud"] = "unrelated" },
		"wrong nonce":       func(c map[string]any) { c["nonce"] = "stale" },
		"expired":           func(c map[string]any) { c["exp"] = time.Now().Unix() - 10 },
		"wrong access hash": func(c map[string]any) { c["at_hash"] = "unrelated" },
	} {
		t.Run(name, func(t *testing.T) {
			f := fixtureFor(t)
			q := f.start("lab", permit)
			claims := f.claims("oaiapp_lab", "subject", q.Get("nonce"))
			alter(claims)
			scope := requestedScopes
			f.grant(q, "oaiapp_lab", tokenReply{Access: "access", Refresh: "refresh", IDToken: f.sign(claims), Type: "Bearer", ExpiresIn: 3600, Scope: &scope})
			f.callback(q, url.Values{"client_id": {"oaiapp_lab"}, "code": {"reply-code"}}, http.StatusBadRequest)
			if _, _, err := f.token(t.Context(), f.root, "lab", permit); err != ErrSignInRequired {
				t.Fatalf("invalid token created a usable session: %v", err)
			}
		})
	}
	f := fixtureFor(t)
	q := f.start("lab", permit)
	bad := f.sign(f.claims("oaiapp_lab", "subject", q.Get("nonce")))
	i := strings.LastIndexByte(bad, '.') + 1
	replacement := byte('A')
	if bad[i] == replacement {
		replacement = 'B'
	}
	bad = bad[:i] + string(replacement) + bad[i+1:]
	f.grant(q, "oaiapp_lab", tokenReply{IDToken: bad})
	f.callback(q, url.Values{"client_id": {"oaiapp_lab"}, "code": {"reply-code"}}, http.StatusBadRequest)
	if _, _, err := f.token(t.Context(), f.root, "lab", permit); err != ErrSignInRequired {
		t.Fatalf("invalid signature created a registration: %v", err)
	}
	q = f.start("lab", permit)
	f.grant(q, "oaiapp_lab", tokenReply{IDToken: f.sign(f.claims("oaiapp_lab", "subject", q.Get("nonce")))})
	f.callback(q, url.Values{"scope": {requestedScopes}, "client_id": {"oaiapp_lab"}, "code": {"reply-code"}}, http.StatusBadRequest)
	if token, identity, err := f.token(t.Context(), f.root, "lab", permit); err != ErrConsentRequired || token != "" || identity == "" {
		t.Fatalf("callback scopes or identity alone enabled inference: %v", err)
	}
	q = f.start("lab", permit)
	if q.Get("client_id") != "oaiapp_lab" || q.Get("prompt") != "consent" || q.Has("agent_name_hint") {
		t.Fatal("consent recovery did not reuse the identity-only registration")
	}
}

func TestRotatingRefreshAndLogout(t *testing.T) {
	f := fixtureFor(t)
	f.register("lab", "oaiapp_lab", "subject", 1)
	root, err := os.OpenRoot(f.root.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	id := f.sign(f.claims("oaiapp_lab", "subject", ""))
	b := encode(t, tokenReply{Access: "replacement-access", Refresh: "replacement-refresh", IDToken: id, Type: "Bearer", ExpiresIn: 3600})
	f.respond(func(w http.ResponseWriter, r *http.Request) {
		if r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("refresh_token") != "refresh-oaiapp_lab" ||
			r.PostForm.Get("client_id") != "oaiapp_lab" || r.PostForm.Has("scope") {
			t.Errorf("unexpected refresh request: %v", r.PostForm)
		}
		w.Write(b)
	})
	var callers sync.WaitGroup
	for _, home := range []*os.Root{root, f.root} {
		callers.Go(func() {
			token, identity, err := f.token(t.Context(), home, "lab", permit)
			if err != nil || token != "replacement-access" || identity == "" {
				t.Errorf("rotated token unavailable to both callers: %q, %v", token, err)
			}
		})
	}
	callers.Wait()
	if s := f.session("lab"); f.exchanges.Load() != 2 || s.IDToken != id || s.Refresh != "replacement-refresh" {
		t.Fatal("refresh did not serialize or persist the entire replacement token set")
	}
	var revoked int
	f.revoke = func(w http.ResponseWriter, r *http.Request) {
		revoked++
		if r.Method != http.MethodPost || r.ParseForm() != nil || r.PostForm.Get("client_id") != "oaiapp_lab" ||
			r.PostForm.Get("token_type_hint") != "refresh_token" || r.PostForm.Get("token") != "replacement-refresh" {
			t.Errorf("invalid revocation request: %v", r.PostForm)
		}
		if revoked == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}
	if err := f.logout(root, "lab", permit); err != nil || revoked != 2 {
		t.Fatalf("revocation did not recover: calls=%d, %v", revoked, err)
	}
	if s := f.session("lab"); s.Access != "" || s.Refresh != "" || s.IDToken != "" || s.ClientID != "oaiapp_lab" || s.Subject != "subject" {
		t.Fatal("logout retained tokens or discarded the registration")
	}
	if _, _, err := f.token(t.Context(), root, "lab", permit); err != ErrSignInRequired {
		t.Fatalf("logged-out token still available: %v", err)
	}
}

func TestRefreshFailureAndRevocationPolicy(t *testing.T) {
	f := fixtureFor(t)
	f.register("lab", "oaiapp_lab", "subject", 1)
	f.respond(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "private-upstream-error", http.StatusServiceUnavailable)
	})
	if _, _, err := f.token(t.Context(), f.root, "lab", permit); err != errProvider {
		t.Fatalf("refresh exposed a raw provider failure: %v", err)
	}
	if f.session("lab").Refresh == "" {
		t.Fatal("transient failure erased the renewable session")
	}
	f.respond(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":"refresh_token_reused"}`)
	})
	if _, _, err := f.token(t.Context(), f.root, "lab", permit); err != ErrSignInRequired {
		t.Fatalf("terminal failure did not request reauthorization: %v", err)
	}
	if s := f.session("lab"); s.ClientID != "oaiapp_lab" || s.Refresh != "" || s.IDToken != "" || s.Access != "" {
		t.Fatal("terminal refresh failure did not clear all credentials while retaining registration")
	}
	f.register("second", "oaiapp_second", "subject", 3600)
	f.revocationURL = "https://invalid.example/revoke"
	if err := f.logout(f.root, "second", permit); err != ErrRevocationUnconfirmed {
		t.Fatalf("invalid revocation destination did not warn about local-only logout: %v", err)
	}
	if _, _, err := f.token(t.Context(), f.root, "second", permit); err != ErrSignInRequired {
		t.Fatalf("failed revocation left local session usable: %v", err)
	}
}

func TestRegistrationRetriesWithIssuedClientOnlyAfterExchange(t *testing.T) {
	f := fixtureFor(t)
	q := f.start("lab", permit)
	f.callback(q, url.Values{"code": {"reply-code"}}, http.StatusBadRequest)
	if f.exchanges.Load() != 0 {
		t.Fatal("authorization code redeemed without the issued client ID")
	}
	q = f.start("lab", permit)
	f.respond(func(w http.ResponseWriter, r *http.Request) {
		if r.PostForm.Get("client_id") != "oaiapp_issued" {
			t.Errorf("authorization used a different client: %v", r.PostForm)
		}
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":"invalid_grant"}`)
	})
	f.callback(q, url.Values{"client_id": {"oaiapp_issued"}, "code": {"reply-code"}}, http.StatusBadRequest)
	q = f.start("lab", permit)
	if q.Get("client_id") != "oaiapp_issued" || q.Has("agent_name_hint") {
		t.Fatal("the replacement authorization lost the issued client")
	}
	f.callback(q, url.Values{"client_id": {"swapped"}, "code": {"reply-code"}}, http.StatusBadRequest)
	if f.exchanges.Load() != 1 {
		t.Fatal("reauthorization exchanged a code for a different client")
	}
}

func TestRefreshRejectsDifferentIdentityAndChecksNewGrant(t *testing.T) {
	f := fixtureFor(t)
	f.register("lab", "oaiapp_lab", "subject", 1)
	prior := f.session("lab")
	wrong := f.sign(f.claims("oaiapp_lab", "someone-else", ""))
	b := encode(t, tokenReply{Access: "access", Refresh: "refresh", IDToken: wrong, Type: "Bearer", ExpiresIn: 3600})
	f.respond(func(w http.ResponseWriter, _ *http.Request) { w.Write(b) })
	if token, _, err := f.token(t.Context(), f.root, "lab", permit); err != errIdentity || token != "" {
		t.Fatalf("different verified refresh identity was accepted: %v", err)
	}
	if s := f.session("lab"); s.Access != prior.Access || s.Refresh != prior.Refresh || s.IDToken != prior.IDToken {
		t.Fatal("identity mismatch replaced the stored session")
	}
	scope := "openid email offline_access resource.invoke"
	narrowed := encode(t, tokenReply{Access: "access", Refresh: "refresh", Scope: &scope, Type: "Bearer", ExpiresIn: 3600})
	f.respond(func(w http.ResponseWriter, _ *http.Request) { w.Write(narrowed) })
	if token, identity, err := f.token(t.Context(), f.root, "lab", permit); err != ErrConsentRequired || token != "" || identity != prior.identity() {
		t.Fatalf("refresh ignored the narrower scope or lost the verified identity: %v", err)
	}
}
