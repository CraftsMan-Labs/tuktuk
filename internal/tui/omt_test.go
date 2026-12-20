package tui

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func receiveOMT(t *testing.T, a *console) {
	t.Helper()
	if a.results == nil {
		t.Fatal("expected a plugin request")
	}
	select {
	case result := <-a.results:
		if result.err != nil {
			t.Fatal(result.err)
		}
		a.receive(result)
	case <-time.After(time.Second):
		t.Fatal("plugin request did not complete")
	}
}

func TestOMTPaletteSearchReviewsPermissionAndKeepsDraft(t *testing.T) {
	const listing = `[{"id":"omt-workspace","title":"oh-my-tuktuk","enabled":true,"installed":true},{"id":"git","title":"Git","permission":"approved-git","enabled":false,"installed":true}]`
	const home = `{"text":"Agent workspace","actions":[{"label":"Recent runs","op":"runs"}]}`
	a := console{ctx: t.Context(), width: 80, height: 24, plain: true, omtStyle: omtStyle{key: "f2"}}
	a.api = api{"http://127.0.0.1:1", "operator", func(r *http.Request, _ time.Duration) (*http.Response, error) {
		body := ""
		switch r.Method + " " + r.URL.Path {
		case "GET /api/plugins/builtins":
			body = listing
		case "POST /api/plugins/builtins/omt-workspace/run":
			body = home
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}}
	defer a.stopRequest()
	a.openChat()
	a.chat.draft, a.chat.cursor = "don't lose this", 6
	a.handle(key{name: "f2"})
	receiveOMT(t, &a)
	receiveOMT(t, &a)
	a.handle(key{name: "paste", text: "changes"})
	frame := strings.Join(a.frame(), "\n")
	if !strings.Contains(frame, "Git") || !strings.Contains(frame, "Needs permission") || strings.Contains(frame, "Recent runs") {
		t.Fatalf("wrong workspace search results:\n%s", frame)
	}
	a.handle(key{name: "enter"})
	a.handle(key{name: "paste", text: "enable"})
	a.handle(key{name: "enter"})
	if a.busy() || !strings.Contains(strings.Join(a.frame(), "\n"), "approved-git") {
		t.Fatal("selected plugin did not require a separate typed permission review")
	}
	a.handle(key{name: "esc"})
	if a.input != "changes" {
		t.Fatal("leaving permission review lost the palette search")
	}
	a.handle(key{name: "esc"})
	if a.layer != "" || a.chat.draft != "don't lose this" || a.chat.cursor != 6 {
		t.Fatal("leaving palette changed the draft or its selection")
	}
}

func TestOMTBundleInstallationDoesNotEnablePlugins(t *testing.T) {
	const before = `[{"id":"omt-workspace","title":"oh-my-tuktuk","permission":"workspace.navigate","installed":false,"enabled":false}]`
	const after = `[{"id":"omt-workspace","title":"oh-my-tuktuk","permission":"workspace.navigate","installed":true,"enabled":false}]`
	a := console{ctx: t.Context(), width: 80, height: 24, plain: true}
	a.api = api{"http://127.0.0.1:1", "operator", func(r *http.Request, _ time.Duration) (*http.Response, error) {
		body := before
		switch r.Method + " " + r.URL.Path {
		case "GET /api/plugins/builtins":
		case "POST /api/plugins/builtins/distribution":
			var change map[string]string
			if err := json.UnmarshalRead(r.Body, &change); err != nil || change["name"] != "oh-my-tuktuk/developer" || change["action"] != "install" {
				t.Errorf("wrong distribution request: %v, %v", change, err)
			}
			body = after
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}}
	defer a.stopRequest()
	a.openChat()
	a.openBuiltins()
	receiveOMT(t, &a)
	for _, k := range []string{"b", "down", "down", "i"} {
		a.handle(key{name: k})
	}
	a.handle(key{name: "paste", text: "install"})
	a.handle(key{name: "enter"})
	if a.busy() {
		t.Fatal("paste approved a bundle change")
	}
	for _, c := range "install" {
		a.handle(key{name: string(c), text: string(c)})
	}
	a.handle(key{name: "enter"})
	receiveOMT(t, &a)
	a.handle(key{name: "esc"})
	a.handle(key{name: "enter"})
	if a.busy() || !strings.Contains(strings.Join(a.frame(), "\n"), "enable oh-my-tuktuk") {
		t.Fatal("installed plugin did not enter a separate permission review")
	}
}
