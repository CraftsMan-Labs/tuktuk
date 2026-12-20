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
	"tuktuk/internal/model"
)

func TestFindReviewRequiresTypedScope(t *testing.T) {
	for _, tc := range []struct{ input, kind, name, scope string }{
		{`/find file "my report.txt"`, "file", "my report.txt", "home"},
		{"/find folder gummy", "folder", "gummy", "home"},
		{"/find file gummy", "file", "gummy", "machine"},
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
			for _, text := range []string{"TUKTUK   /   Chat", tc.input, "Local search · Review required", "Kind: " + tc.kind, "Name: " + quote(tc.name), "/proc /sys /dev /run", "respects filesystem permissions"} {
				if !strings.Contains(frame, text) {
					t.Fatalf("missing %q in review:\n%s", text, frame)
				}
			}
			a.handle(key{name: "enter"})
			a.handle(key{name: "paste", text: tc.scope})
			a.handle(key{name: "enter"})
			typeKeys(&a, strings.ToUpper(tc.scope))
			a.handle(key{name: "history-up"})
			a.handle(key{name: "enter"})
			if a.busy() || a.layer != "" || a.chat.latestFind().state != findReview || a.findScope != "" {
				t.Fatal("blank, pasted, uppercase or recalled scope started a search")
			}
			if a.chat.draft != "" || !strings.Contains(strings.Join(a.frame(), "\n"), "> Scope:") {
				t.Fatal("scope review reused the draft or left the chat composer")
			}
			typeKeys(&a, tc.scope)
			if !a.busy() {
				t.Fatal("typed scope did not start a search")
			}
			receiveFindTest(t, &a)
			frame = strings.Join(a.frame(), "\n")
			if !strings.Contains(frame, `/tmp/private-result\x1b]52;data`) || strings.Contains(frame, "\x1b") ||
				!strings.Contains(frame, "Local search ("+tc.scope+") · Complete") || !strings.Contains(frame, "> Message TukTuk") {
				t.Fatal("unsafe or missing search result", frame)
			}
			a.handle(key{name: "paste", text: "a new draft"})
			if !slices.Equal(a.chat.messages, prior) || !slices.Equal(a.chat.history, []string{"previous question"}) ||
				!strings.Contains(strings.Join(a.frame(), "\n"), "private-result") || a.chat.draft != "a new draft" || a.layer != "" || a.busy() {
				t.Fatal("local search leaked into chat/history or blocked the next message")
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

func TestManualFindEscapeAbortsRequestAndKeepsDraft(t *testing.T) {
	started := make(chan struct{})
	a := console{ctx: t.Context(), height: 10, width: 48, plain: true}
	t.Cleanup(a.stopRequest)
	a.api = api{"http://127.0.0.1:1", "operator", func(r *http.Request, _ time.Duration) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"text":"/late/stale-result"}`))}, nil
	}}
	a.openChat()
	a.openFind(findRequest{Kind: "folder", Name: "gummy"}, "/find folder gummy")
	a.chat.draft, a.chat.cursor = "machine", 3
	a.chat.draftSource = modelKey{binding: "original-destination"}
	typeKeys(&a, "machine")
	if a.busy() {
		t.Fatal("accepted a scope before the full review was visible")
	}
	a.handle(key{name: "end"})
	a.handle(key{name: "history-up"})
	a.handle(key{name: "enter"})
	if a.busy() {
		t.Fatal("existing draft or history became a scope approval")
	}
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
	if a.busy() || a.results != nil || a.layer != "" || a.chat.cursor != 3 || a.chat.draft != "machine" ||
		a.chat.draftSource.binding != "original-destination" || a.findScope != "" ||
		strings.Contains(strings.Join(a.rows, "\n"), "stale-result") ||
		!strings.Contains(strings.Join(a.rows, "\n"), "Local search (machine) · Canceled") {
		t.Fatal("cancellation changed the bound draft, lost its inline status or displayed a stale result")
	}
}

func TestFindAssistantProseRemainsChat(t *testing.T) {
	for _, reply := range []string{"Use /find folder gummy", "```\n/find folder gummy\n```", "/find folder gummy\n/quit", "/find folder gummy", "find the folder called gummy"} {
		a := console{height: 24, width: 80}
		a.openChat()
		a.chat.messages, a.chat.runID = []string{"Look up the requested folder"}, "root"
		a.pending = query{kind: "submit", command: &action{verb: "authorize"}}
		a.receive(update{partial: reply})
		if a.findActive() {
			t.Fatalf("stream opened a search for %q", reply)
		}
		a.receive(update{view: &engine.View{
			Summary: engine.Summary{ID: "root", PlanID: "chat", Status: "completed"}, LastSeq: 4,
			Tasks: []engine.Task{{ID: "root", Output: &reply}},
		}})
		if a.layer != "" || a.busy() || len(a.chat.entries) != 0 || !slices.Equal(a.chat.messages, []string{"Look up the requested folder", reply}) {
			t.Fatalf("assistant prose was treated as a local proposal: %q", reply)
		}
	}
}

func receiveFindTest(t *testing.T, a *console) {
	t.Helper()
	select {
	case u := <-a.results:
		a.receive(u)
	case <-time.After(time.Second):
		t.Fatal("request did not return")
	}
}

func TestFindStaysBetweenModelTurnsWithoutSendingLocalData(t *testing.T) {
	const lookup = "/find folder private-target"
	const question = "find a folder named gummy"
	const cluster = "東京👩‍👩‍👧‍👦e\u0301"
	path := "/private/**literal**/" + strings.Repeat(cluster, 12) + "\u202e"
	a := console{ctx: t.Context(), width: 88, height: 25, plain: true}
	a.chat.target = destination{account: "lab", name: "demo", mode: "local", binding: strings.Repeat("a", 64)}
	a.chat.messages = []string{"Earlier question", "Earlier answer"}
	t.Cleanup(a.stopRequest)
	a.api = api{"http://127.0.0.1:1", "operator-secret", func(r *http.Request, _ time.Duration) (*http.Response, error) {
		var body string
		switch r.URL.Path {
		case "/api/ui/find":
			body = `{"text":` + encoded(path) + `}`
		case "/api/v1/chat":
			var req engine.ChatRequest
			if err := json.UnmarshalRead(r.Body, &req); err != nil || req.Prompt != encoded([]string{"Earlier question", "Earlier answer", question}) || len(req.Tools) != 0 || req.MaxTurns != 0 {
				t.Errorf("plain model turn had the wrong prompt or tools: %+v (%v)", req, err)
			}
			body = `{"id":"next","status":"pending","planId":"chat","lastSeq":1,"tasks":[{"id":"next","phase":"model","model":{"seq":1,"account":"lab","model":"demo","prompt":` + encoded(req.Prompt) + `}}]}`
		case "/api/v1/runs/next/model":
			body = "{\"delta\":\"Next answer\"}\n" +
				"{\"view\":{\"id\":\"next\",\"status\":\"completed\",\"planId\":\"chat\",\"lastSeq\":4,\"tasks\":[{\"id\":\"next\",\"output\":\"Next answer\"}]}}\n"
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/x-ndjson"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}}
	a.openChat()
	a.handle(key{name: "\x07"})
	typeKeys(&a, lookup)
	typeKeys(&a, "home")
	receiveFindTest(t, &a)
	a.showModels([]model.Account{{Account: "lab", Models: []string{"demo"}, Mode: "local", Status: "ready", Binding: a.chat.target.binding}})
	a.handle(key{name: "enter"}) // Reselecting the same model must preserve text-only mode.
	typeKeys(&a, question)
	for range 3 {
		receiveFindTest(t, &a)
	}
	for _, width := range []int{88, 48, 72} {
		a.width = width
		a.transcript()
		transcript := strings.Join(a.rows, "\n")
		last := -1
		for _, item := range []string{"Earlier question", "Earlier answer", lookup, "Local search (home) · Complete", "/private/**literal**/", question, "Next answer", "Execution"} {
			if at := strings.Index(transcript, item); at <= last {
				t.Fatalf("%q out of order at %d cells: %q", item, width, transcript)
			} else {
				last = at
			}
		}
		if strings.Count(transcript, "👩‍👩‍👧‍👦") != 12 || strings.Count(transcript, "e\u0301") != 12 ||
			!strings.Contains(transcript, `\u202e`) || strings.ContainsAny(transcript, "\u202e\x1b") {
			t.Fatalf("bad path wrapping or escaping: %q", transcript)
		}
		for _, row := range a.rows {
			if cellWidth(row) > width-5 {
				t.Fatalf("row exceeds terminal width: %q", row)
			}
		}
	}
	if !slices.Equal(a.chat.history, []string{question}) {
		t.Fatal("local input leaked into composer history", a.chat.history)
	}
}

func TestFindRetentionAndConversationBoundaries(t *testing.T) {
	account := model.Account{Account: "lab", Models: []string{"demo", "other"}, Mode: "local", Status: "ready", Binding: strings.Repeat("a", 64)}
	for _, reset := range []string{"new", "branch", "resume", "switch"} {
		t.Run(reset, func(t *testing.T) {
			a := console{height: 24, width: 88, plain: true}
			a.openChat()
			typeKeys(&a, "/find folder oldest-local-search")
			a.handle(key{name: "esc"})
			for range findLimit {
				typeKeys(&a, "/find folder recent-local-search")
				a.handle(key{name: "esc"})
			}
			localTurns := func() string { return strings.Join(a.rows, "\n") }
			if got := localTurns(); strings.Contains(got, "oldest-local-search") || strings.Count(got, "Local search · Canceled") != findLimit {
				t.Fatal("retention did not keep exactly the most recent searches", got)
			}
			a.showModels([]model.Account{account})
			a.handle(key{name: "enter"})
			a.openModels()
			a.handle(key{name: "esc"})
			if got := localTurns(); strings.Count(got, "Local search · Canceled") != findLimit || a.chat.target.binding == "" {
				t.Fatal("first model selection or browsing cleared local turns", got)
			}
			a.chat.messages = []string{"A real question", "A real answer"}
			a.transcript()
			switch reset {
			case "new":
				typeKeys(&a, "/new")
			case "branch":
				typeKeys(&a, "/branch")
				a.handle(key{name: "enter"})
			case "resume":
				a.workspaceResult(query{kind: "resume"}, update{session: engine.Session{
					SessionSummary: engine.SessionSummary{ID: "resume", Account: account.Account, Model: "demo"},
					Binding:        account.Binding, Messages: []string{"Resumed question", "Resumed answer"},
				}})
			case "switch":
				a.openModels()
				a.handle(key{name: "down"})
				a.handle(key{name: "enter"})
			}
			if strings.Contains(localTurns(), "recent-local-search") || len(a.chat.entries) != 0 {
				t.Fatal("local turns crossed a conversation boundary", localTurns())
			}
		})
	}
}

func TestFindRetryRequiresFreshReview(t *testing.T) {
	a := console{ctx: t.Context(), width: 80, height: 24, plain: true}
	a.api = api{"http://127.0.0.1:1", "operator", func(r *http.Request, _ time.Duration) (*http.Response, error) {
		var req findRequest
		if err := json.UnmarshalRead(r.Body, &req); err != nil {
			t.Error(err)
		}
		if req.Scope == "home" {
			return &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"text":"/retry-result"}`))}, nil
	}}
	t.Cleanup(a.stopRequest)
	a.openChat()
	typeKeys(&a, "/find folder gummy")
	typeKeys(&a, "home")
	receiveFindTest(t, &a)
	if a.layer != "" || !strings.Contains(strings.Join(a.frame(), "\n"), "already running on the server") {
		t.Fatal("failure did not appear in chat")
	}
	a.handle(key{name: "\x19"})
	a.handle(key{name: "enter"})
	if a.busy() || a.findScope != "" {
		t.Fatal("retry reused the previous approval")
	}
	typeKeys(&a, "machine")
	receiveFindTest(t, &a)
	transcript := strings.Join(a.rows, "\n")
	if !strings.Contains(transcript, "Local search (home) · Failed") || !strings.Contains(transcript, "Local search (machine) · Complete") ||
		!strings.Contains(transcript, "/retry-result") || strings.Count(transcript, "/find folder gummy") != 1 {
		t.Fatal("retry displaced the failed turn or invented a user prompt", transcript)
	}
}
