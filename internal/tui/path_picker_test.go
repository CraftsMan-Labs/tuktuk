package tui

import (
	"strings"
	"testing"

	"tuktuk/internal/workspace"
)

func TestPathCompletionInsertsTextWithoutSending(t *testing.T) {
	a := console{width: 48, height: 10, plain: true}
	a.openChat()
	c := &a.chat
	c.target = destination{account: "lab", name: "demo", mode: "local", binding: strings.Repeat("a", 64), grant: &workspace.Grant{ID: "stage", Files: []string{"src/b.go", "src/a.go"}, Tools: []string{"read"}}}
	a.handle(key{name: "paste", text: "Explain @"})
	if got := strings.Join(a.frame(), "\n"); !strings.Contains(got, "> src/") {
		t.Fatal(got)
	}
	a.handle(key{name: "enter"})
	a.handle(key{name: "down"})
	a.handle(key{name: "enter"})
	if c.draft != "Explain src/b.go " || c.draftSource != c.target.modelKey() || a.layer != "" || a.busy() {
		t.Fatal(c.draft, a.layer)
	}
	a.handle(key{name: "\x15"})
	a.handle(key{name: "paste", text: "@a.go"})
	a.handle(key{name: "esc"})
	if strings.Contains(strings.Join(a.frame(), "\n"), "src/a.go") || c.draft != "@a.go" {
		t.Fatal("dismissed completion changed the draft")
	}
	a.handle(key{name: "\x15"})
	a.handle(key{name: "paste", text: "see src/a"})
	a.handle(key{name: "\t"})
	if c.draft != "see src/a.go " || a.busy() {
		t.Fatal(c.draft)
	}
}
