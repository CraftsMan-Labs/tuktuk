package siwc

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestInteractiveLoginRequiresVerifiedCallback(t *testing.T) {
	f := fixtureFor(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err := f.signIn(ctx, f.root, "work", permit, func(link string) error {
		u, err := url.Parse(link)
		if err != nil {
			return err
		}
		q := u.Query()
		f.callback(q, url.Values{"state": {"wrong"}}, http.StatusBadRequest)
		scope := requestedScopes
		id := f.sign(f.claims("oaiapp_work", "subject", q.Get("nonce")))
		f.grant(q, "oaiapp_work", tokenReply{IDToken: id, Access: "access", Refresh: "refresh", Type: "Bearer", ExpiresIn: 3600, Scope: &scope})
		f.callback(q, url.Values{"client_id": {"oaiapp_work"}, "code": {"reply-code"}}, http.StatusOK)
		return nil
	})
	if err != nil || f.session("work").Access != "access" || f.exchanges.Load() != 1 {
		t.Fatal("registration failed", err)
	}
	ctx2, stop := context.WithCancel(ctx)
	defer stop()
	err = f.signIn(ctx2, f.root, "work", permit, func(string) error { stop(); return nil })
	if !errors.Is(err, context.Canceled) || f.session("work").Access != "access" {
		t.Fatal("cancelled replacement destroyed previous login", err)
	}
}
