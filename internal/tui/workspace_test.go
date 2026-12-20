package tui

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/pathsearch"
)

func TestProvisionalReplyNeverBecomesHistory(t *testing.T) {
	for _, mode := range []string{"complete", "disconnect", "mismatched run", "error"} {
		t.Run(mode, func(t *testing.T) {
			a := console{ctx: t.Context(), width: 80, height: 20, plain: true}
			a.openChat()
			a.chat.messages = []string{"question", "answer", "next"}
			a.chat.runID = "this"
			a.api.send = func(r *http.Request, _ time.Duration) (*http.Response, error) {
				body := `{"delta":"in progress\u001b]52"}` + "\n"
				switch mode {
				case "complete", "mismatched run":
					id := "this"
					if mode != "complete" {
						id = "other"
					}
					body += `{"view":{"id":"` + id + `","status":"completed","planId":"chat","lastSeq":4,"tasks":[{"id":"` + id + `","output":"recorded"}]}}` + "\n"
				case "error":
					body += `{"error":"provider diagnostic"}` + "\n"
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/x-ndjson"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			}
			a.api.url = "http://127.0.0.1:1"
			a.load(query{kind: "submit", id: "this", command: &action{verb: "authorize", path: "runs/this/model", body: []byte("{}")}})
			t.Cleanup(a.stopRequest)
			a.receive(<-a.results)
			if !a.busy() || len(a.chat.messages) != 3 || !strings.Contains(a.chat.partial, "in progress") || strings.Contains(strings.Join(a.frame(), "\n"), "\x1b]") {
				t.Fatal("untrusted or committed partial")
			}
			a.receive(<-a.results)
			want := []string{"question", "answer"}
			if mode == "complete" {
				want = append(want, "next", "recorded")
			}
			if !slices.Equal(a.chat.messages, want) || a.chat.partial != "" || a.busy() || strings.Contains(a.notice, "provider diagnostic") {
				t.Fatal(a.chat.messages, a.notice)
			}
		})
	}
}

func TestResumeAndBranchWithoutDiscovery(t *testing.T) {
	a := console{ctx: t.Context(), width: 80, height: 20, plain: true}
	a.openChat()
	original := []string{"first", "one", "second", "two"}
	session := engine.Session{SessionSummary: engine.SessionSummary{ID: "source", Account: "lab", Model: "demo"}, Binding: strings.Repeat("a", 64), Messages: original}
	session.ToolCalls = []agent.Observation{
		{Tool: "calculate", Input: "6*7", Result: "42", CallID: "call-latest"},
		{Tool: "find_path", Input: `{"kind":"file","name":"private-query"}`, Result: agent.FindPrivate, CallID: "find-latest"},
		{Tool: "find_path", Input: `{"kind":"file","name":"shared-query"}`, Result: pathsearch.SharedPrefix + "# shared source", CallID: "shared-latest"},
	}
	a.workspaceResult(query{kind: "resume"}, update{session: session})
	rows := strings.Join(a.rows, "\n")
	if !strings.Contains(rows, "Tool · calculate") || strings.Index(rows, "Tool · calculate") >= strings.LastIndex(rows, "Assistant\n") {
		t.Fatal("completed checkpoint omitted its latest run's call", rows)
	}
	if !strings.Contains(rows, "Local search · Complete (private results not saved)") || !strings.Contains(rows, "Local search · File excerpt recorded for sharing") ||
		strings.Contains(rows, "private-query") || strings.Contains(rows, "shared-query") || strings.Contains(rows, "# shared source") || strings.Contains(rows, "guess matches") {
		t.Fatal("resumed searches did not distinguish private status from recorded excerpts", rows)
	}
	typeKeys(&a, "blocked")
	if a.busy() || a.chat.draft != "blocked" || !strings.Contains(a.notice, "read-only") {
		t.Fatal("cold resume spent old authority")
	}
	a.handle(key{name: "\x15"})
	typeKeys(&a, "/branch")
	a.handle(key{name: "home"})
	a.handle(key{name: "enter"})
	if !slices.Equal(a.chat.messages, original[:2]) || a.chat.runID != "" || a.busy() {
		t.Fatal("branch included later messages or dispatched")
	}
	if strings.Contains(strings.Join(a.rows, "\n"), "Tool · calculate") {
		t.Fatal("branch included a call from a dropped turn")
	}
	a.chat.messages = append(a.chat.messages, "different")
	if original[2] != "second" {
		t.Fatal("branch overwrote source")
	}
}

func TestActivityOpensSpecificTaskWithoutApproval(t *testing.T) {
	a := console{ctx: t.Context(), width: 80, height: 20, plain: true}
	a.openChat()
	a.chat.draft = "unfinished"
	a.api.url = "http://127.0.0.1:1"
	a.api.send = func(r *http.Request, _ time.Duration) (*http.Response, error) {
		if r.Method != "GET" {
			t.Error("activity executed a command")
		}
		body := `{"items":[{"id":"run","taskId":"child","decision":true,"phase":"approval"}]}`
		if r.URL.Path == "/api/v1/runs/run" {
			body = `{"id":"run","status":"pending","planId":"review","lastSeq":3,"tasks":[{"id":"run","phase":"approval","approval":{"prompt":"Root"}},{"id":"child","phase":"approval","approval":{"prompt":"Child decision"}}]}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	t.Cleanup(a.stopRequest)
	a.handle(key{name: "\x14"})
	a.receive(<-a.results)
	a.handle(key{name: "enter"})
	a.receive(<-a.results)
	if a.screen != "detail" || a.layer != "" || a.selected().ID != "child" || a.chat.draft != "unfinished" || !strings.Contains(strings.Join(a.frame(), "\n"), "Child decision") {
		t.Fatal(a.screen, a.layer, a.task)
	}
}
