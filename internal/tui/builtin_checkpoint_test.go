package tui

import (
	"slices"
	"strings"
	"testing"

	"tuktuk/internal/builtin"
	"tuktuk/internal/model"
)

func TestBuiltinCheckpointPreservesDraftAndPreventsBindingSwitch(t *testing.T) {
	a := console{ctx: t.Context(), width: 80, height: 24, plain: true}
	a.openChat()
	account := model.Account{Account: "lab", Models: []string{"demo"}, Mode: "local", Status: "ready", Binding: strings.Repeat("a", 64)}
	a.chat.catalog.replace([]model.Account{account})
	a.chat.messages = []string{"current question", "current answer"}
	a.chat.draft = "unsent work"
	a.overlay("plugins")
	a.plugins.tools = builtinPanel{active: true, items: []builtin.Info{{Plugin: builtin.Plugin{ID: "omt-context", Title: "Context management"}, Installed: true, Enabled: true}}}
	source := &builtin.Checkpoint{ID: "source", Account: account.Account, Model: "demo", Binding: account.Binding}
	a.builtinResult(query{kind: "tool"}, update{toolPage: builtin.Page{Context: "Prior checkpoint evidence", Checkpoint: source}})
	a.handle(key{name: "c"})
	if a.chat.draft != "unsent work" || !slices.Equal(a.chat.messages, []string{"current question", "current answer"}) {
		t.Fatal("checkpoint replaced a nonempty draft")
	}
	a.chat.replaceDraft(0, len(a.chat.draft), "")
	a.handle(key{name: "c"})
	if a.chat.draft != "Context:\nPrior checkpoint evidence" || a.chat.target.binding != account.Binding || len(a.chat.messages) != 0 || a.busy() {
		t.Fatal("applying context copied unrelated messages, changed destination, or sent automatically")
	}

	account.Binding = strings.Repeat("b", 64)
	a.showModels([]model.Account{account})
	a.handle(key{name: "enter"})
	if a.chat.target.binding == account.Binding || a.chat.draft != "Context:\nPrior checkpoint evidence" {
		t.Fatal("changed binding inherited destination-bound context")
	}
	// The review boundary still rejects the draft even if the target changes
	// independently of the model picker.
	a.chat.target = destination{account: account.Account, name: "demo", binding: account.Binding, mode: "local"}
	a.sendChat()
	if a.busy() || a.chat.draft == "" || !strings.Contains(a.notice, "original model account") {
		t.Fatal("the mismatched destination could submit the bound context")
	}
}
