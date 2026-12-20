package tui

import (
	"strings"
	"testing"

	"tuktuk/internal/model"
	"tuktuk/internal/plan"
)

func TestSwitchBindingClearsTranscriptNotDraft(t *testing.T) {
	a := console{height: 24, width: 80}
	a.openChat()
	account := model.Account{Account: "lab", Models: []string{"demo"}, Mode: "local", Status: "ready", Binding: strings.Repeat("a", 64)}
	typeKeys(&a, "question")
	if a.chat.draft != "question" || a.busy() {
		t.Fatal("draft was lost or sent before model selection")
	}
	a.showModels([]model.Account{account})
	a.handle(key{name: "enter"})
	a.chat.messages = []string{"private", "reply"}
	account.Binding = strings.Repeat("b", 64)
	a.showModels([]model.Account{account})
	a.handle(key{name: "enter"})
	if len(a.chat.messages) != 0 || a.chat.draft != "question" || a.chat.target.binding != account.Binding || a.busy() {
		t.Fatal("changed authority leaked conversation, lost draft or sent automatically")
	}
}

func TestChatPasteAndOversizedContext(t *testing.T) {
	a := console{height: 12, width: 48, plain: true}
	a.openChat()
	a.chat.target = destination{account: "lab", name: "demo", binding: strings.Repeat("a", 64)}
	a.handle(key{name: "paste", text: "q\n/model\r\x1b]52;malicious\a"})
	if strings.Contains(strings.Join(a.frame(), "\n"), "\x1b") || a.busy() || a.chat.draft == "" {
		t.Fatal("paste executed as commands or leaked an escape sequence")
	}
	a.chat.messages = []string{"first", strings.Repeat("x", plan.MaxModelPromptBytes)}
	a.handle(key{name: "enter"})
	if len(a.chat.messages) != 2 || a.chat.draft == "" || a.busy() || !strings.Contains(a.notice, "/new") {
		t.Fatal("oversized chat truncated or sent")
	}
}

func TestModelPickerFiltersWithinAccountAndPreservesDraft(t *testing.T) {
	a := console{height: 14, width: 80, plain: true}
	a.openChat()
	a.handle(key{name: "paste", text: "unfinished question"})
	account := model.Account{
		Account: "work", Mode: "chatgpt", Status: "ready", Binding: strings.Repeat("a", 64),
		URL: "https://api.openai.com/v1", Models: []string{"first", "second", "third"},
		Labels: map[string]string{"first": "Quick", "second": "Deep reasoning", "third": "Deep coding"},
	}
	other := account
	other.Account, other.Binding = "personal", strings.Repeat("b", 64)
	a.showModels([]model.Account{other, account})
	frame := func() string { return strings.Join(a.frame(), "\n") }
	if !strings.Contains(frame(), "Quick") || !strings.Contains(frame(), "Deep coding") {
		t.Fatal("catalog not visible together", frame())
	}
	a.handle(key{name: "paste", text: "WORK deep"})
	if strings.Contains(frame(), "personal") || strings.Contains(frame(), "Quick") || !strings.Contains(frame(), "Deep reasoning") {
		t.Fatal("account and display-name filter", frame())
	}
	a.handle(key{name: "down"})
	a.handle(key{name: "enter"})
	if a.chat.target.name != "third" || a.chat.target.binding != account.Binding || a.chat.draft != "unfinished question" || a.busy() {
		t.Fatal("wrong model, changed draft, or sent a request")
	}
	a.showModels([]model.Account{other, account})
	if !strings.Contains(frame(), "> * Deep coding") {
		t.Fatal("did not reopen on active model", frame())
	}
	typeKeys(&a, "missing")
	if !strings.Contains(frame(), "No matches") || a.layer != "picker" || a.busy() {
		t.Fatal("empty search selected a model or opened login")
	}
	a.handle(key{name: "\x15"})
	a.handle(key{name: "home"})
	a.handle(key{name: "esc"})
	if a.chat.target.name != "third" || a.chat.draft != "unfinished question" {
		t.Fatal("cancel changed selection or draft")
	}
}

func TestModelPickerScrollAndClippedDestination(t *testing.T) {
	a := console{height: 10, width: 48, plain: true}
	a.openChat()
	a.showModels([]model.Account{{
		Account: "lab", Mode: "local", Status: "ready", Binding: strings.Repeat("a", 64),
		URL:    "http://127.0.0.1:8080/" + strings.Repeat("x", 180),
		Models: []string{"one", "two", "three", "four", "five", "six"},
	}})
	a.handle(key{name: "pgdn"})
	if got := strings.Join(a.frame(), "\n"); !strings.Contains(got, ">   five") || strings.Contains(got, "one ") {
		t.Fatal("selection not scrolled into view", got)
	}
	a.handle(key{name: "enter"})
	if a.layer != "model-info" || a.chat.target.binding != "" {
		t.Fatal("accepted a clipped destination without review")
	}
	a.handle(key{name: "end"})
	if !strings.Contains(strings.Join(a.frame(), "\n"), "/responses") {
		t.Fatal("destination truncated")
	}
	a.handle(key{name: "enter"})
	if a.chat.target.name != "five" {
		t.Fatal("review changed selection")
	}
}
