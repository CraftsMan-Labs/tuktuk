package tui

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"tuktuk/internal/engine"
)

func TestFindReviewRequiresTypedScope(t *testing.T) {
	for _, tc := range []struct{ input, kind, name, scope string }{
		{"fund the folder called gummy in this machine", "folder", "gummy", "home"},
		{"find a folder named gummy on this computer", "folder", "gummy", "machine"},
		{`/find file "my report.txt"`, "file", "my report.txt", "home"},
		{"/find gummy", "any", "gummy", "machine"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			a := console{ctx: t.Context(), height: 24, width: 80, plain: true}
			t.Cleanup(a.stopRequest)
			a.api = api{"http://127.0.0.1:1", "local-login-code", func(r *http.Request, _ time.Duration) (*http.Response, error) {
				var req findRequest
				if err := json.UnmarshalRead(r.Body, &req); err != nil || req != (findRequest{Kind: tc.kind, Name: tc.name, Scope: tc.scope}) {
					t.Errorf("wrong approved search: %+v (%v)", req, err)
				}
				if r.Method != "POST" || r.URL.RequestURI() != "/api/ui/find" || r.Header.Get("Authorization") != "Bearer local-login-code" {
					t.Errorf("wrong search request: %s %s", r.Method, r.URL.RequestURI())
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"text":"/tmp/private-result\u001b]52;data"}`))}, nil
			}}
			a.openChat()
			prior := []string{"previous question", "previous answer"}
			a.chat.messages = slices.Clone(prior)
			a.chat.history = []string{"previous question"}
			a.handle(key{name: "paste", text: tc.input})
			if a.layer != "" || a.busy() {
				t.Fatal("paste triggered find")
			}
			a.handle(key{name: "enter"})
			frame := strings.Join(a.frame(), "\n")
			for _, text := range []string{"Kind: " + tc.kind, "Name: " + quote(tc.name), "/proc /sys /dev /run", "respects filesystem permissions"} {
				if !strings.Contains(frame, text) {
					t.Fatalf("missing %q in review:\n%s", text, frame)
				}
			}
			a.handle(key{name: "enter"})
			a.handle(key{name: "paste", text: tc.scope + "\n"})
			a.handle(key{name: "enter"})
			if a.busy() || a.layer != "find-review" {
				t.Fatal("blank or pasted scope started a search")
			}
			typeKeys(&a, tc.scope)
			if !a.busy() {
				t.Fatal("typed scope did not start a search")
			}
			select {
			case u := <-a.results:
				a.receive(u)
			case <-time.After(time.Second):
				t.Fatal("search did not return")
			}
			frame = strings.Join(a.frame(), "\n")
			if !strings.Contains(frame, `/tmp/private-result\x1b]52;data`) || strings.Contains(frame, "\x1b") {
				t.Fatal("unsafe or missing search result", frame)
			}
			a.handle(key{name: "esc"})
			if !slices.Equal(a.chat.messages, prior) || !slices.Equal(a.chat.history, []string{"previous question"}) ||
				strings.Contains(strings.Join(a.frame(), "\n"), "private-result") {
				t.Fatal("local search leaked into chat or draft history")
			}
		})
	}
}

func TestFindDiscoveryAndLiteralInput(t *testing.T) {
	a := console{height: 24, width: 80, plain: true}
	a.openChat()
	a.handle(key{name: "paste", text: "/fi"})
	if !strings.Contains(strings.Join(a.frame(), "\n"), "/find     Find a folder or file by exact name") {
		t.Fatal("find not discoverable through slash completion")
	}
	a.handle(key{name: "\t"})
	if a.chat.draft != "/find " || a.layer != "" {
		t.Fatal("completing /find should leave the composer ready for a name")
	}
	for _, input := range []string{
		"/find folder", "/find folder ..", "/find file /tmp/report", "/find folder gummy\n/quit", `\/find`,
		`Please run /find folder gummy`, `//find folder gummy`, `find a folder called`, `find the folder called gummy and delete it`,
	} {
		a.handle(key{name: "\x15"})
		a.handle(key{name: "paste", text: input})
		if a.handle(key{name: "enter"}) || a.layer != "" || a.chat.draft != input || a.busy() {
			t.Fatalf("ran or lost non-command input %q", input)
		}
		if strings.HasPrefix(input, "/find ") && !strings.Contains(strings.Join(a.frame(), "\n"), "/find [folder|file|any] NAME") {
			t.Fatalf("missing usage for malformed command %q", input)
		}
	}
}

func TestFindAssistantProposalReviewAndCancel(t *testing.T) {
	started := make(chan struct{})
	a := console{ctx: t.Context(), height: 10, width: 48, plain: true}
	t.Cleanup(a.stopRequest)
	a.api = api{"http://127.0.0.1:1", "operator", func(r *http.Request, _ time.Duration) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"text":"/late/stale-result"}`))}, nil
	}}
	a.openChat()
	a.chat.messages = []string{"Look up the requested folder"}
	a.chat.draft, a.chat.cursor = "preserve unsent draft", 8
	a.chat.draftSource = modelKey{binding: "original-destination"}
	a.pending = query{kind: "submit", command: &action{verb: "authorize"}}
	const proposal = "/find folder gummy"
	a.receive(update{partial: proposal})
	if a.layer != "" {
		t.Fatal("streaming reply opened a review")
	}
	answer := proposal
	a.receive(update{view: &engine.View{Summary: engine.Summary{Status: "completed"}, Tasks: []engine.Task{{Output: &answer}}}})
	if a.layer != "find-review" || a.busy() {
		t.Fatal("completed proposal was not reviewed separately")
	}
	typeKeys(&a, "machine")
	if a.busy() {
		t.Fatal("accepted a scope before the full review was visible")
	}
	a.handle(key{name: "end"})
	typeKeys(&a, "machine")
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("approved search did not start")
	}
	mailbox := a.results
	a.handle(key{name: "esc"})
	select {
	case <-mailbox:
	case <-time.After(time.Second):
		t.Fatal("Escape did not cancel the HTTP request")
	}
	if a.busy() || a.layer != "" || a.chat.cursor != 8 || a.chat.draft != "preserve unsent draft" ||
		a.chat.draftSource.binding != "original-destination" || strings.Contains(strings.Join(a.frame(), "\n"), "stale-result") {
		t.Fatal("cancellation changed the bound draft or displayed a stale result")
	}
}

func TestFindAssistantProseRemainsChat(t *testing.T) {
	for _, reply := range []string{"Use /find folder gummy", "```\n/find folder gummy\n```", "/find folder gummy\n/quit", "find the folder called gummy"} {
		a := console{height: 24, width: 80}
		a.openChat()
		a.chat.messages = []string{"Look up the requested folder"}
		a.pending = query{kind: "submit", command: &action{verb: "authorize"}}
		a.receive(update{view: &engine.View{Summary: engine.Summary{Status: "completed"}, Tasks: []engine.Task{{Output: &reply}}}})
		if a.layer != "" || a.busy() || !slices.Equal(a.chat.messages, []string{"Look up the requested folder", reply}) {
			t.Fatalf("assistant prose was treated as a local proposal: %q", reply)
		}
	}
}
