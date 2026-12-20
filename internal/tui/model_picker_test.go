package tui

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tuktuk/internal/model"
)

func TestModelSheetWarmOpenAndRefresh(t *testing.T) {
	acct := model.Account{Account: "lab", Mode: "local", Status: "ready", Binding: strings.Repeat("a", 64), Models: []string{"alpha", "beta"}}
	updated := acct
	updated.Binding, updated.Models = strings.Repeat("b", 64), []string{"gamma"}
	var requests atomic.Int32
	a := console{ctx: t.Context(), height: 24, width: 80, plain: true}
	a.api = api{"http://127.0.0.1:1", "test", func(r *http.Request, _ time.Duration) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/models" {
			t.Errorf("unexpected picker request: %s %s", r.Method, r.URL.Path)
		}
		status, body := http.StatusOK, encoded([]model.Account{acct})
		switch requests.Add(1) {
		case 2:
			status, body = http.StatusServiceUnavailable, ""
		case 3:
			body = encoded([]model.Account{updated})
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	}}
	t.Cleanup(a.stopRequest)
	a.openChat()
	press := func(name string) { a.handle(key{name: name}) }
	finish := func() {
		t.Helper()
		if !a.busy() {
			t.Fatal("explicit model discovery did not start")
		}
		a.receive(<-a.results)
	}
	frame := func() string { return strings.Join(a.frame(), "\n") }

	press("\x10")
	finish()
	press("down")
	press("enter")
	if a.chat.target.name != "beta" || a.busy() {
		t.Fatal("selecting beta should not send a request")
	}
	a.chat.messages = []string{"Earlier question", "Earlier reply"}
	a.transcript()
	a.chat.draft, a.chat.cursor = "finish later", 6

	press("\x10")
	got := frame()
	beta, alpha := strings.Index(got, "> * beta"), strings.Index(got, "alpha")
	if a.busy() || requests.Load() != 1 || beta < 0 || alpha < 0 || beta >= alpha || !strings.Contains(got, " / recent") || !strings.Contains(got, "Earlier reply") {
		t.Fatal("warm open did not show recent models and the underlying transcript", got)
	}
	a.handle(key{name: "paste", text: "beta"})
	if a.busy() || requests.Load() != 1 || strings.Contains(frame(), "alpha") {
		t.Fatal("filtering should use the in-memory catalog")
	}
	press("\x12")
	finish()
	if a.layer != "picker" || a.filter != "beta" || !strings.Contains(frame(), "Check models.json:") || a.chat.target.binding != acct.Binding {
		t.Fatal("failed refresh discarded the last known catalog or trapped the picker")
	}
	press("\x12")
	finish()
	if _, ok := a.cachedDestination(acct.Account, "beta", acct.Binding); ok || a.chat.target.binding != "" || len(a.chat.messages) != 0 {
		t.Fatal("replacement catalog left stale authority or live context")
	}
	press("\x15")
	if !strings.Contains(frame(), "gamma") || strings.Contains(frame(), "Earlier reply") {
		t.Fatal("picker did not render the replacement catalog and cleared transcript")
	}
	press("esc")
	if a.chat.draft != "finish later" || a.chat.cursor != 6 {
		t.Fatal("refresh or dismiss changed the draft or caret")
	}
}

func TestModelPickerOfflineResumeRequiresExactSelection(t *testing.T) {
	acct := model.Account{Account: "lab", Mode: "local", Status: "ready", Binding: strings.Repeat("a", 64), Models: []string{"alpha", "beta"}}
	a := console{height: 14, width: 80}
	a.chat.target = destination{account: acct.Account, name: "alpha", binding: acct.Binding}
	a.chat.messages = []string{"resumed question", "resumed answer"}
	a.openChat()
	a.showModels([]model.Account{acct})
	if a.chat.target.mode != "" {
		t.Fatal("discovery activated an offline resumed target without selection")
	}
	if _, ok := a.cachedDestination("LAB", "alpha", acct.Binding); ok {
		t.Fatal("resume accepted an inexact account")
	}
	if _, ok := a.cachedDestination("lab", "alpha", strings.Repeat("b", 64)); ok {
		t.Fatal("resume accepted a different binding")
	}
	a.handle(key{name: "enter"})
	if a.chat.target.mode != "local" || len(a.chat.messages) != 2 || a.chat.messages[1] != "resumed answer" || a.busy() {
		t.Fatal("selecting the exact destination discarded the resumed turn or sent it")
	}
	a.handle(key{name: "\x10"})
	a.handle(key{name: "down"})
	a.handle(key{name: "enter"})
	if a.chat.target.name != "beta" || len(a.chat.messages) != 0 {
		t.Fatal("same binding did not isolate two different models")
	}
}

func TestModelPickerRevocationEvictsOnlyAffectedAccount(t *testing.T) {
	personal := model.Account{Account: "personal", Mode: "chatgpt", Status: "ready", Binding: strings.Repeat("a", 64), Models: []string{"alpha"}}
	work := model.Account{Account: "work", Mode: "local", Status: "ready", Binding: strings.Repeat("b", 64), Models: []string{"beta"}}
	a := console{height: 14, width: 80, plain: true}
	a.openChat()
	a.showModels([]model.Account{personal, work})
	a.handle(key{name: "enter"})
	a.chat.messages, a.chat.draft, a.chat.cursor = []string{"private", "reply"}, "draft", 2
	a.authResult(query{kind: "disconnect", id: personal.Account}, update{err: model.ErrRevocation})
	if a.chat.target.binding != "" || len(a.chat.messages) != 0 || a.chat.draft != "draft" || a.chat.cursor != 2 {
		t.Fatal("local sign-out did not drop the active account without changing the draft")
	}
	if _, ok := a.cachedDestination(personal.Account, "alpha", personal.Binding); ok {
		t.Fatal("locally revoked binding remained resumable")
	}
	a.handle(key{name: "\x10"})
	frame := strings.Join(a.frame(), "\n")
	if a.busy() || !strings.Contains(frame, "beta") || strings.Contains(frame, "alpha") {
		t.Fatal("local sign-out did not preserve the unrelated warm catalog", frame)
	}
}
