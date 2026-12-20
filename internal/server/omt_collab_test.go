package server

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tuktuk/internal/builtin"
	"tuktuk/internal/home"
)

func TestCollabGuestHTTPBoundary(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ctx, stop := context.WithCancel(t.Context())
	secret := home.Token(32)
	h, e, err := newHandler(ctx, root, host, secret)
	if err != nil {
		stop()
		t.Fatal(err)
	}
	defer func() {
		stop()
		e.Stop()
		e.Wait()
		<-h.watchDone
	}()
	call := func(method, path, auth, from, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		if from != "" {
			r.Header.Set("Origin", from)
		}
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}
	const plugin = builtinPath + "/omt-collab"
	bearer := "Bearer " + secret
	call("GET", collabPath+"/snapshot", bearer, "", "", 403)
	if w := call("GET", collabPath, "", "", "", 200); w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("guest page requires credential-safe cache and referrer policy")
	}
	call("POST", builtinPath+"/distribution", bearer, "", `{"name":"omt-collab","action":"install"}`, 200)
	var items []builtin.Info
	if err := json.Unmarshal(call("GET", builtinPath, bearer, "", "", 200).Body.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	var permission string
	for _, item := range items {
		if item.ID == "omt-collab" {
			permission = item.Permission
		}
	}
	if permission == "" {
		t.Fatal("missing collaboration permission")
	}
	setPermission := func(enabled bool) {
		t.Helper()
		body, err := json.Marshal(struct {
			Enabled    bool   `json:"enabled"`
			Permission string `json:"permission"`
		}{enabled, permission})
		if err != nil {
			t.Fatal(err)
		}
		call("POST", plugin+"/permission", bearer, "", string(body), 200)
	}
	setPermission(true)
	run := func(req builtin.Request) builtin.Page {
		t.Helper()
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		var p builtin.Page
		if err := json.Unmarshal(call("POST", plugin+"/run", bearer, "", string(body), 200).Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	room := run(builtin.Request{Op: "create", Input: "Shared session"})
	var issue builtin.Request
	for _, a := range room.Actions {
		if a.Op == "controller" {
			issue = builtin.Request{Op: a.Op, Key: a.Key}
		}
	}
	link := run(issue)
	_, token, ok := strings.Cut(link.Text, "/collab#")
	if !ok || strings.Contains(link.Text, secret) {
		t.Fatal("expected an invitation without the operator credential")
	}
	token, _, _ = strings.Cut(token, "\n")
	guest := "TukTuk-Invite " + token
	call(http.MethodGet, "/api/plans", guest, "", "", 401)
	call("POST", plugin+"/run", guest, origin, `{"op":"open"}`, 401)
	call("GET", collabPath+"/snapshot", bearer, "", "", 403)
	call("GET", collabPath+"/snapshot", guest, "https://example.org", "", 403)

	var snapshot builtin.CollabSnapshot
	if err := json.Unmarshal(call("GET", collabPath+"/snapshot?after=0", guest, "", "", 200).Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(struct {
		Revision  uint64 `json:"revision"`
		CommandID string `json:"commandId"`
		Text      string `json:"text"`
	}{snapshot.Revision, home.Token(16), "One guest post"})
	if err != nil {
		t.Fatal(err)
	}
	call("POST", collabPath+"/send", guest, "", string(body), 403)
	call("POST", collabPath+"/send", bearer, origin, string(body), 403)
	call("POST", collabPath+"/send", guest, origin, string(body), 200)
	w := call("GET", collabPath+"/snapshot?after=0", guest, "", "", 200)
	if err := json.Unmarshal(w.Body.Bytes(), &snapshot); err != nil || len(snapshot.Frames) != 1 || snapshot.Frames[0].Text != "One guest post" || strings.Contains(w.Body.String(), token) {
		t.Fatalf("unexpected guest snapshot: %+v, %v", snapshot, err)
	}
	setPermission(false)
	call("GET", collabPath+"/snapshot", guest, "", "", 403)
	call("POST", collabPath+"/send", guest, origin, string(body), 403)
	setPermission(true)
	call("GET", collabPath+"/snapshot", guest, "", "", 403)
}
