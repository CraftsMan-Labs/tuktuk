// Package siwc manages local Sign in with ChatGPT registrations and sessions.
package siwc

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"tuktuk/internal/home"
	"tuktuk/internal/plan"
)

const (
	callbackPath   = "/auth/callback"
	loginLifetime  = 10 * time.Minute
	commandTimeout = 10 * time.Second
)

var (
	errInvalidAccount = errors.New("invalid ChatGPT account label")
	errNotAllowed     = errors.New("ChatGPT sign-in is no longer enabled for this account")

	// ErrSignInRequired means the account needs a fresh authorization.
	ErrSignInRequired = errors.New("sign in with ChatGPT to use this account")
	// ErrConsentRequired means the account is known but has no inference grant.
	ErrConsentRequired = errors.New("ChatGPT plan use is not enabled; sign in again to grant permission")

	// ErrRevocationUnconfirmed means logout cleared the local tokens only.
	ErrRevocationUnconfirmed = errors.New("signed out locally, but OpenAI session revocation was not confirmed; disconnect TukTuk in ChatGPT Settings")
)

// Begin starts a browser sign-in. stillAllowed rechecks the caller's current
// policy before the asynchronous callback exchanges or saves tokens.
func Begin(root *os.Root, account string, stillAllowed func() bool) (string, error) {
	if stillAllowed == nil {
		return "", errNotAllowed
	}
	return provider.begin(context.Background(), root, account, stillAllowed, nil)
}

// SignIn keeps an interactive attempt tied to the operator connection. Unlike
// Begin (the detached CLI flow), abandoning the dialog stops its callback.
func SignIn(ctx context.Context, root *os.Root, account string, allowed func() bool, present func(string) error) error {
	return provider.signIn(ctx, root, account, allowed, present)
}

func (o oauth) signIn(ctx context.Context, root *os.Root, account string, allowed func() bool, present func(string) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	link, err := o.begin(ctx, root, account, allowed, done)
	if err != nil {
		return err
	}
	if err := present(link); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
}

type attempt struct {
	clientID, state, nonce, verifier, redirect string
	allowed                                    func() bool
}

func (a attempt) marker() string {
	h := sha256.Sum256([]byte(a.state))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func (o oauth) begin(parent context.Context, root *os.Root, account string, allowed func() bool, result chan<- error) (string, error) {
	if !plan.ValidID(account) {
		return "", errInvalidAccount
	}
	if allowed == nil || !allowed() {
		return "", errNotAllowed
	}
	ctx, cancel := context.WithTimeout(parent, commandTimeout)
	defer cancel()
	host, err := hostID(ctx, root)
	if err != nil {
		return "", err
	}
	dir, err := accountDir(root, account, true)
	if err != nil {
		return "", errStorage
	}
	defer dir.Close()
	f, err := lock(ctx, dir)
	if err != nil {
		return "", err
	}
	defer f.Close()
	key, err := listenerKey(f)
	if err != nil {
		return "", err
	}
	s, err := load(dir)
	if err != nil {
		return "", err
	}
	a := attempt{
		clientID: s.ClientID, state: home.Token(32), nonce: home.Token(32), verifier: home.Token(32), allowed: allowed,
	}
	if a.clientID == "" {
		a.clientID = s.RetryClient
		if a.clientID == "" {
			a.clientID = dynamicClient
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", errors.New("cannot start the local ChatGPT sign-in callback")
	}
	a.redirect = "http://" + l.Addr().String() + callbackPath
	s.Pending, s.RetryClient = a.marker(), ""
	if err := save(dir, s); err != nil {
		l.Close()
		return "", err
	}
	stopCallback(key)
	o.serve(parent, l, root, account, a, key, result)
	challenge := sha256.Sum256([]byte(a.verifier))
	q := url.Values{
		"client_id": {a.clientID}, "redirect_uri": {a.redirect}, "response_type": {"code"},
		"scope": {requestedScopes}, "resource": {resource}, "ext_agent_host_id": {host},
		"state": {a.state}, "nonce": {a.nonce}, "code_challenge_method": {"S256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])},
	}
	if a.clientID == dynamicClient {
		q.Set("agent_name_hint", "TukTuk")
	} else if s.IDToken != "" && !s.allowsInference() {
		q.Set("prompt", "consent")
	}
	// Returning sign-in uses OpenAI's account selector. Never release retained
	// ID tokens in an authorization URL passed through the CLI/operator API.
	return authorizeEndpoint + "?" + q.Encode(), nil
}

type callbackKey struct{ dev, ino uint64 }

type callbackServer struct {
	net.Listener
	*http.Server
}

func (s *callbackServer) close() {
	s.Listener.Close()
	s.Server.Close()
}

var callbacks sync.Map // callbackKey → *callbackServer

func listenerKey(f *os.File) (callbackKey, error) {
	st, err := f.Stat()
	if err != nil {
		return callbackKey{}, errStorage
	}
	sys := st.Sys().(*syscall.Stat_t)
	return callbackKey{uint64(sys.Dev), uint64(sys.Ino)}, nil
}

func stopCallback(key callbackKey) {
	if srv, found := callbacks.LoadAndDelete(key); found {
		srv.(*callbackServer).close()
	}
}

func (o oauth) serve(parent context.Context, l net.Listener, root *os.Root, account string, a attempt, key callbackKey, result chan<- error) {
	ctx, cancel := context.WithTimeout(parent, loginLifetime)
	srv := &http.Server{
		ReadHeaderTimeout: 3 * time.Second, IdleTimeout: 3 * time.Second,
		WriteTimeout: operationTimeout + time.Second, MaxHeaderBytes: 8 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	var consumed atomic.Bool
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		if r.Method != http.MethodGet || r.Host != l.Addr().String() || r.URL.Path != callbackPath ||
			r.URL.RawPath != "" || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			http.Error(w, "Invalid ChatGPT callback.", http.StatusBadRequest)
			return
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q["state"]) != 1 || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(a.state)) != 1 || ctx.Err() != nil {
			http.Error(w, "ChatGPT sign-in could not be verified.", http.StatusBadRequest)
			return
		}
		if !consumed.CompareAndSwap(false, true) {
			http.Error(w, "This ChatGPT sign-in has already been used.", http.StatusConflict)
			return
		}
		defer func() {
			go func() {
				shutdown, stop := context.WithTimeout(context.Background(), 4*time.Second)
				defer stop()
				if srv.Shutdown(shutdown) != nil {
					srv.Close()
				}
			}()
		}()
		callback, done := context.WithTimeout(r.Context(), operationTimeout)
		defer done()
		err = o.complete(callback, root, account, a, q)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
		} else {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			io.WriteString(w, "ChatGPT sign-in complete. Return to TukTuk.\n")
		}
		if result != nil {
			http.NewResponseController(w).Flush()
			result <- err
		}
	})
	active := &callbackServer{l, srv}
	callbacks.Store(key, active)
	go func() {
		stop := context.AfterFunc(ctx, active.close)
		srv.Serve(l)
		callbacks.CompareAndDelete(key, active)
		stop()
		cancel()
		// Expiry, logout and a replacement attempt can close the listener
		// without ever receiving a valid browser callback.
		if result != nil && !consumed.Load() {
			result <- context.Canceled
		}
	}()
}

func (o oauth) complete(ctx context.Context, root *os.Root, account string, a attempt, q url.Values) error {
	if q.Has("error") {
		return errors.New("ChatGPT sign-in was not authorized; start again from TukTuk")
	}
	if len(q["code"]) != 1 || q.Get("code") == "" || len(q["client_id"]) > 1 ||
		q.Has("iss") && (len(q["iss"]) != 1 || q.Get("iss") != issuer) {
		return errIdentity
	}
	clientID := a.clientID
	if clientID == dynamicClient {
		clientID = q.Get("client_id")
	} else if q.Has("client_id") && q.Get("client_id") != clientID {
		return errIdentity
	}
	if !issuedClient(clientID) {
		return errIdentity
	}
	dir, err := accountDir(root, account, false)
	if err != nil {
		return errStorage
	}
	defer dir.Close()
	f, err := lock(ctx, dir)
	if err != nil {
		return err
	}
	defer f.Close()
	s, err := load(dir)
	if err != nil {
		return err
	}
	if s.Pending != a.marker() || a.allowed != nil && !a.allowed() {
		return errNotAllowed
	}
	t, code, err := o.tokens(ctx, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {q.Get("code")},
		"code_verifier": {a.verifier}, "redirect_uri": {a.redirect}, "resource": {resource},
	})
	if err != nil {
		if code == "invalid_grant" {
			if s.ClientID == "" {
				s.Pending, s.RetryClient = "", clientID
				if err := save(dir, s); err != nil {
					return err
				}
			}
			return errors.New("ChatGPT authorization expired; start sign-in again from TukTuk")
		}
		return err
	}
	if a.allowed != nil && !a.allowed() {
		return errNotAllowed
	}
	c, err := o.verify(ctx, t, clientID, a.nonce)
	if err != nil || (s.ClientID != "" && (s.ClientID != clientID || s.Subject != c.Subject)) {
		return errIdentity
	}
	next := session{ClientID: clientID, Subject: c.Subject, Email: c.Email, IDToken: t.IDToken}
	if err := next.update(t, time.Now()); err != nil {
		return err
	}
	if ctx.Err() != nil || a.allowed != nil && !a.allowed() {
		return errNotAllowed
	}
	if err := save(dir, next); err != nil {
		return err
	}
	if !next.allowsInference() {
		return ErrConsentRequired
	}
	return nil
}

// Token returns an access token and an opaque identifier for this verified registration.
func Token(ctx context.Context, root *os.Root, account string, stillAllowed func() bool) (string, string, error) {
	if stillAllowed == nil {
		return "", "", errNotAllowed
	}
	return provider.token(ctx, root, account, stillAllowed)
}

func (o oauth) token(ctx context.Context, root *os.Root, account string, allowed func() bool) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	dir, err := accountDir(root, account, false)
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", ErrSignInRequired
	}
	if err != nil {
		return "", "", errStorage
	}
	defer dir.Close()
	f, err := lock(ctx, dir)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	if allowed != nil && !allowed() {
		return "", "", errNotAllowed
	}
	s, err := load(dir)
	if err != nil {
		return "", "", err
	}
	if s.ClientID == "" || s.IDToken == "" {
		return "", "", ErrSignInRequired
	}
	if !s.allowsInference() {
		return "", s.identity(), ErrConsentRequired
	}
	if !bearer(s.Access) || s.Refresh == "" {
		return "", "", errStorage
	}
	if s.ExpiresAt <= time.Now().Add(time.Minute).Unix() {
		t, code, err := o.tokens(ctx, url.Values{
			"grant_type": {"refresh_token"}, "client_id": {s.ClientID}, "refresh_token": {s.Refresh}, "resource": {resource},
		})
		if err != nil {
			switch code {
			case "invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused":
				pending := s.Pending
				s.clear()
				s.Pending = pending
				if err := save(dir, s); err != nil {
					return "", "", err
				}
				return "", "", ErrSignInRequired
			case "invalid_client":
				return "", "", errors.New("OpenAI did not accept this registered ChatGPT client")
			default:
				return "", "", err
			}
		}
		if t.Access == "" || t.Refresh == "" {
			return "", "", errProvider
		}
		if t.IDToken != "" {
			if allowed != nil && !allowed() {
				return "", "", errNotAllowed
			}
			c, err := o.verify(ctx, t, s.ClientID, "")
			if err != nil || c.Subject != s.Subject {
				return "", "", errIdentity
			}
			s.IDToken = t.IDToken
			if c.Email != "" {
				s.Email = c.Email
			}
		}
		if err := s.update(t, time.Now()); err != nil {
			return "", "", err
		}
		if err := save(dir, s); err != nil {
			return "", "", err
		}
		if !s.allowsInference() {
			return "", s.identity(), ErrConsentRequired
		}
	}
	if allowed != nil && !allowed() {
		return "", "", errNotAllowed
	}
	return s.Access, s.identity(), nil
}

func (s session) identity() string {
	id := sha256.Sum256([]byte(issuer + "\x00" + s.ClientID + "\x00" + s.Subject))
	return base64.RawURLEncoding.EncodeToString(id[:])
}

// Logout invalidates a pending sign-in and clears credentials, keeping the registration.
// stillAllowed permits remote revocation only while cloud access is allowed.
func Logout(root *os.Root, account string, stillAllowed func() bool) error {
	if stillAllowed == nil {
		return errNotAllowed
	}
	return provider.logout(root, account, stillAllowed)
}

func (o oauth) logout(root *os.Root, account string, allowed func() bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	dir, err := accountDir(root, account, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errStorage
	}
	defer dir.Close()
	f, err := lock(ctx, dir)
	if err != nil {
		return err
	}
	defer f.Close()
	key, err := listenerKey(f)
	if err != nil {
		return err
	}
	stopCallback(key)
	s, err := load(dir)
	if err != nil {
		return err
	}
	revoked := s.Refresh == "" || o.revoke(ctx, s, allowed)
	s.clear()
	if err := save(dir, s); err != nil {
		return err
	}
	if !revoked {
		return ErrRevocationUnconfirmed
	}
	return nil
}
