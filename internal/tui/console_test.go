package tui

import (
	"bufio"
	"bytes"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
)

func inspectTask(t *testing.T, task engine.Task) *console {
	t.Helper()
	task.ID = "root"
	a := &console{ctx: t.Context(), height: 24, width: 80, screen: "detail", view: engine.View{Summary: engine.Summary{ID: "root", PlanID: "finance", Status: "pending"}, Tasks: []engine.Task{task}, LastSeq: 3}}
	a.rebuild()
	t.Cleanup(a.stopRequest)
	return a
}

func typeKeys(a *console, text string) {
	for _, r := range text {
		a.handle(key{name: string(r), text: string(r)})
	}
	a.handle(key{name: "enter"})
}

func TestReviewBindsVisibleRequestAndIgnoresPaste(t *testing.T) {
	a := inspectTask(t, engine.Task{Approval: &engine.Approval{ApprovalSeq: 3, StepID: "ask", Prompt: "Release?\x1b]52;c;dGVzdA==\x07\u202e"}})
	sent := make(chan *http.Request, 1)
	a.api = api{"http://127.0.0.1:1", "test-code", func(r *http.Request, _ time.Duration) (*http.Response, error) {
		sent <- r
		return &http.Response{StatusCode: 409, Body: io.NopCloser(strings.NewReader("secret errors must not render"))}, nil
	}}
	a.handle(key{name: "a"})
	frame := strings.Join(a.frame(), "\n")
	if !strings.Contains(frame, `Release?\x1b]52`) || strings.Contains(frame, "\x1b]") || strings.Contains(frame, "\u202e") {
		t.Fatal(frame)
	}
	a.handle(key{name: "paste", text: "approve"})
	a.handle(key{name: "enter"})
	if a.busy() || a.layer != "confirm" {
		t.Fatal("paste authorized a write")
	}
	// A new approval on the same step must never inherit the old consent.
	a.view.Tasks[0].Approval.ApprovalSeq = 4
	typeKeys(a, "approve")
	if !a.busy() {
		t.Fatal("review did not submit")
	}
	a.receive(<-a.results)
	r := <-sent
	var cmd engine.Decision
	if r.URL.RequestURI() != "/api/v1/runs/root/decision?summary=1" || r.Header.Get("Authorization") != "Bearer test-code" || json.UnmarshalRead(r.Body, &cmd) != nil || cmd.ApprovalSeq != 3 || cmd.Decision != "approve" {
		t.Fatal("wrong authority or decision", cmd)
	}
	if !strings.Contains(a.notice, "409") || !strings.Contains(a.notice, cmd.CommandID) || strings.Contains(a.notice, "secret") || a.busy() {
		t.Fatal(a.notice)
	}
}

func TestModelScopeReviewAndLongPrompt(t *testing.T) {
	m := &engine.ModelPreview{Account: "local", Model: "demo", Seq: 9, Prompt: strings.Repeat("s", 5000) + "END-OF-PROMPT", Agent: &agent.Preview{Turn: 1, MaxTurns: 3, Tools: []string{"calculate"}}}
	a := inspectTask(t, engine.Task{Checkpoint: engine.Checkpoint{Phase: "model"}, Model: m})
	account := model.Account{Account: "local", Mode: "local", URL: "http://127.0.0.1:1234", Status: "ready", Binding: strings.Repeat("a", 64), Models: []string{"demo"}}
	m.Binding = strings.Repeat("b", 64)
	if a.modelConsent([]model.Account{account}) == nil || a.action != nil {
		t.Fatal("accepted a changed binding")
	}
	m.Binding = account.Binding
	if err := a.modelConsent([]model.Account{account}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(a.frame(), "\n"), account.URL) {
		t.Fatal("destination missing")
	}
	typeKeys(a, "authorize")
	if a.busy() || a.input != "" {
		t.Fatal("confirmed without reaching the end of the prompt")
	}
	a.handle(key{name: "end"})
	if !strings.Contains(strings.Join(a.frame(), "\n"), "END-OF-PROMPT") {
		t.Fatal("truncated prompt")
	}
	var cmd engine.ModelRequest
	if json.Unmarshal(a.action.body, &cmd) != nil || cmd.MaxTurns != 3 || cmd.Seq != 9 || cmd.Binding != account.Binding {
		t.Fatalf("lost consent scope: %+v", cmd)
	}
}

func TestPasteBoundaryAndChangedRows(t *testing.T) {
	r := bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", plan.MaxInput+1)+"\rstart\r\x1b[201~q"), 16)
	k, err := paste(r)
	next, _ := r.ReadByte()
	if err != nil || k.name != "oversize" || next != 'q' {
		t.Fatal("paste leaked keystrokes")
	}
	a := inspectTask(t, engine.Task{Checkpoint: engine.Checkpoint{Phase: "done"}})
	var out bytes.Buffer
	if err := a.draw(&out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	a.notice = "Waiting for receiver"
	if err := a.draw(&out); err != nil || !strings.Contains(out.String(), a.notice) || strings.Contains(out.String(), "finance") {
		t.Fatal("unexpected repaint", out.String(), err)
	}
	out.Reset()
	if err := a.draw(&out); err != nil || out.Len() != 0 {
		t.Fatal("idle redraw", err)
	}
}

func TestLateNotificationCannotReplaceNewFocus(t *testing.T) {
	a := inspectTask(t, engine.Task{Approval: &engine.Approval{StepID: "first", ApprovalSeq: 3, Prompt: "Proceed?"}})
	cancelled := make(chan struct{})
	a.api = api{"http://127.0.0.1:1", "code", func(r *http.Request, _ time.Duration) (*http.Response, error) {
		if r.URL.Path == "/api/v1/plans" {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`["invoice"]`))}, nil
		}
		<-r.Context().Done()
		close(cancelled)
		return nil, r.Context().Err()
	}}
	a.watch()
	a.handle(key{name: "n"})
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("leaked subscription")
	}
	a.receive(<-a.results)
	if a.screen != "plans" || !strings.Contains(strings.Join(a.frame(), "\n"), "invoice") {
		t.Fatal("new screen replaced by stale response")
	}
}
