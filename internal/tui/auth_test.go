package tui

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"tuktuk/internal/model"
)

const authLink = "https://auth.openai.com/api/accounts/authorize?redirect_uri=http%3A%2F%2F127.0.0.1%3A12345%2Fauth%2Fcallback&code_challenge_method=S256&state=synthetic"

func TestLoginRejectsUnsafeBrowserTarget(t *testing.T) {
	for _, bad := range []string{strings.Replace(authLink, "auth.openai.com", "auth.openai.com@elsewhere.test", 1), strings.Replace(authLink, "127.0.0.1", "elsewhere.test", 1), authLink + "\x1b\\"} {
		if loginURL(bad) {
			t.Fatal("unsafe browser destination")
		}
	}
}

func TestLoginInComposer(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "terminal test")
	acct := model.Account{Account: "personal", Mode: "chatgpt", Binding: strings.Repeat("a", 64), Models: []string{"demo"}, Status: "ready", URL: "https://api.openai.com/v1"}
	a := console{ctx: t.Context(), width: 90, height: 24}
	a.api = api{"http://127.0.0.1:1", "test", func(r *http.Request, _ time.Duration) (*http.Response, error) {
		body := ""
		status := 200
		switch r.URL.Path {
		case "/api/v1/models/accounts":
			body = `{"accounts":["personal"],"setup":false}`
		case "/api/v1/models/connect":
			body = encoded(map[string]string{"url": authLink}) + "\n" + encoded(acct) + "\n"
		case "/api/v1/models/logout":
			status = 204
		default:
			t.Error("unexpected request", r.URL.Path)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	}}
	a.openChat()
	t.Cleanup(a.stopRequest)
	typeKeys(&a, "/login")
	a.receive(<-a.results)
	if a.busy() || a.layer != "login" {
		t.Fatal("skipped account confirmation")
	}
	a.handle(key{name: "enter"})
	a.receive(<-a.results)
	if a.layer != "browser" || !a.busy() || a.chat.target.binding != "" {
		t.Fatal("URL treated as successful login")
	}
	a.receive(<-a.results)
	if a.layer != "picker" || strings.Contains(strings.Join(a.frame(), "\n"), "synthetic") {
		t.Fatal("login URL retained or model picker missing")
	}
	a.handle(key{name: "enter"})
	if a.chat.target.name != "demo" || a.busy() {
		t.Fatal("expected model selection without inference")
	}
	a.chat.messages = []string{"private", "response"}
	typeKeys(&a, "/logout")
	a.receive(<-a.results)
	a.handle(key{name: "enter"})
	a.receive(<-a.results)
	if a.chat.target.binding != "" || len(a.chat.messages) != 0 {
		t.Fatal("signed-out conversation still active")
	}
}

func TestCommandPickerAtMinimumSize(t *testing.T) {
	a := console{width: 48, height: 10}
	a.openChat()
	a.handle(key{name: "/", text: "/"})
	a.handle(key{name: "up"})
	if !strings.Contains(strings.Join(a.frame(), "\n"), "> /quit") {
		t.Fatal("highlight is off-screen")
	}
	a.handle(key{name: "\t"})
	if a.chat.draft != "/quit" || a.busy() {
		t.Fatal("Tab ran a command instead of filling it")
	}
	a.handle(key{name: "esc"})
	if a.chat.draft != "" || a.screen != "chat" {
		t.Fatal("Escape did not dismiss suggestions")
	}
}
