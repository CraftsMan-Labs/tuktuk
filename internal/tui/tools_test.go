package tui

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"tuktuk/internal/builtin"
	"tuktuk/internal/extensions"
)

func TestProviderKeepsKeyOutOfChat(t *testing.T) {
	for down, mode := range []string{"custom", "custom-responses", "anthropic"} {
		t.Run(mode, func(t *testing.T) {
			a := console{ctx: t.Context(), width: 80, height: 24, plain: true}
			a.openChat()
			defer a.stopRequest()
			const secret = "private-credential"
			a.api = api{"http://127.0.0.1:1", "operator", func(r *http.Request, _ time.Duration) (*http.Response, error) {
				var req struct {
					Account string   `json:"account"`
					URL     string   `json:"url"`
					Mode    string   `json:"mode"`
					Models  []string `json:"models"`
					Key     string   `json:"key"`
				}
				if r.URL.Path != "/api/v1/models/custom" || r.Header.Get("Authorization") != "Bearer operator" ||
					json.UnmarshalRead(r.Body, &req) != nil || req.Account != "team" || req.URL != "https://example.org/v1" ||
					req.Key != secret || req.Mode != mode || !slices.Equal(req.Models, []string{"org/alpha", "beta"}) {
					t.Error("provider submission did not match the reviewed account")
				}
				return &http.Response{StatusCode: 409, Body: io.NopCloser(strings.NewReader(secret))}, nil
			}}
			typeKeys(&a, "/provider")
			for range down {
				a.handle(key{name: "down"})
			}
			typeKeys(&a, "")
			typeKeys(&a, "team")
			typeKeys(&a, "http://example.org")
			if a.provider.step != baseStep {
				t.Fatal("accepted remote plain HTTP")
			}
			a.handle(key{name: "\x15"})
			typeKeys(&a, "https://example.org/v1/")
			typeKeys(&a, "org/alpha, beta")
			a.handle(key{name: "paste", text: "save"})
			typeKeys(&a, "")
			if a.provider.step != providerReview {
				t.Fatal("pasted approval accepted")
			}
			typeKeys(&a, "save")
			a.handle(key{name: "paste", text: secret})
			check := func() {
				if strings.Contains(strings.Join(a.frame(), "\n"), secret) || a.chat.draft != "" {
					t.Fatal("key appeared in terminal or chat")
				}
			}
			check()
			typeKeys(&a, "")
			if !a.busy() || a.input != "" {
				t.Fatal("provider not submitted or key retained")
			}
			a.receive(<-a.results)
			check()
			a.handle(key{name: "esc"})
			check()
		})
	}
}

func TestPluginDisplayCannotSendTerminalCommands(t *testing.T) {
	a := console{width: 48, height: 10, plain: true}
	a.openChat()
	a.chat.draft = "unfinished"
	a.overlay("plugins")
	a.plugins.mode = "live"
	a.plugins.live = []extensions.Widget{{ID: "note", Title: "Notes", Text: "\x1b]52;c;abc\a\u202e"}}
	a.showLiveCards()
	frame := strings.Join(a.frame(), "\n")
	if strings.ContainsAny(frame, "\x1b\a\u202e") || !strings.Contains(frame, `\x1b]52`) {
		t.Fatal("unsafe or missing plugin text", frame)
	}
	a.plugins.live = nil
	a.showLiveCards()
	if strings.Contains(strings.Join(a.frame(), "\n"), "Notes") || a.chat.draft != "unfinished" {
		t.Fatal("revoked card retained or draft lost")
	}
}

func TestBuiltinConfirmationAndDraftIsolation(t *testing.T) {
	a := console{ctx: t.Context(), width: 80, height: 24, plain: true}
	a.openChat()
	a.chat.draft = "existing"
	a.overlay("plugins")
	a.plugins.tools = builtinPanel{active: true, items: []builtin.Info{{Plugin: builtin.Plugin{ID: "memory", Title: "Memory"}, Enabled: true}}}
	page := builtin.Page{Text: "Private note", Actions: []builtin.Action{{Label: "Save", Op: "create", Prompt: "Enter text", Confirm: "Write to local memory?"}}}
	a.builtinResult(query{kind: "tool"}, update{toolPage: page})
	a.handle(key{name: "enter"})
	a.handle(key{name: "paste", text: "sensitive\n\x1b]52;test\a"})
	a.handle(key{name: "enter"})
	a.handle(key{name: "paste", text: "run"})
	a.handle(key{name: "enter"})
	frame := strings.Join(a.frame(), "\n")
	if a.busy() || strings.Contains(frame, "\x1b") || !strings.Contains(frame, "Write to local memory?") {
		t.Fatal("pasted input triggered a write or leaked a terminal escape", frame)
	}
	a.handle(key{name: "esc"})
	if a.input != "" || a.plugins.tools.request.Input != "" || a.chat.draft != "existing" {
		t.Fatal("cancel retained private input or changed the draft")
	}
	a.builtinResult(query{kind: "tool"}, update{toolPage: builtin.Page{Context: "/quit"}})
	if a.chat.draft != "existing" {
		t.Fatal("note was inserted without an explicit choice")
	}
	a.handle(key{name: "c"})
	if a.busy() || a.chat.draft != "existing\n\nContext:\n/quit" || a.layer != "" || a.plugins.tools.page.Context != "" {
		t.Fatal("manual context insertion lost the draft or sent a command")
	}
}
