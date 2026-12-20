package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
	"tuktuk/internal/policy"
)

const agentsTestPlan = `{"version":1,"id":"monitor","start":"first","steps":[
{"id":"first","type":"agent","account":"lab","model":"demo","prompt":"Collect the result.","tools":["calculate"],"maxTurns":2,"reviewFinal":true,"next":"second"},
{"id":"second","type":"agent","account":"lab","model":"demo","prompt":"Check the result.","tools":["calculate"],"maxTurns":2,"next":"end"},
{"id":"end","type":"end"}]}`

func agentsTestEngine(t *testing.T) (Host, *os.Root) {
	t.Helper()
	t.Setenv("TUKTUK_PROFILE", "")
	root, err := home.Open(t.TempDir() + "/home")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	e, err := engine.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Stop(); e.Wait() })
	if err := home.Atomic(root, "workflows/monitor.json", []byte(agentsTestPlan)); err != nil {
		t.Fatal(err)
	}
	return Host{Root: root, Engine: e}, root
}

func agentsTestOpen(t *testing.T, host Host, req Request) Page {
	t.Helper()
	page, err := agentsPlugin.Open(t.Context(), host, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Text) > 64<<10 || len(page.Actions) > 100 || !utf8.ValidString(page.Text) {
		t.Fatalf("plugin exceeded page bounds: %d bytes, %d actions", len(page.Text), len(page.Actions))
	}
	return page
}

func agentsTestStart(t *testing.T, e *engine.Engine, id string) engine.View {
	t.Helper()
	v, err := e.Start(policy.Operator, engine.Start{PlanID: "monitor", Input: []byte(`{}`), CommandID: id})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestAgentsMonitorEngineProgress(t *testing.T) {
	host, root := agentsTestEngine(t)
	if err := home.Atomic(root, "workflows/plain.json", []byte(`{"version":1,"id":"plain","start":"end","steps":[{"id":"end","type":"end"}]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Engine.Start(policy.Operator, engine.Start{PlanID: "plain", Input: []byte(`{}`), CommandID: "plain"}); err != nil {
		t.Fatal(err)
	}
	if p := agentsTestOpen(t, host, Request{Op: "open"}); len(p.Actions) != 0 || !strings.Contains(p.Text, "No workflow agents") {
		t.Fatalf("non-agent workflow appeared in the monitor: %q", p.Text)
	}

	answer := "result\x1b[31m " + strings.Repeat("€", 3000) + " unshown-tail"
	secondTurn := make(chan struct{})
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v1/models":
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
		case "/v1/responses":
			reply := `{"tool":"calculate","input":"2+3"}`
			if posts.Add(1) == 2 {
				close(secondTurn)
				select {
				case <-resume:
				case <-req.Context().Done():
					return
				}
				final, _ := json.Marshal(map[string]string{"final": answer})
				reply = string(final)
			}
			fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, reply)
		default:
			http.NotFound(w, req)
		}
	}))
	defer srv.Close()
	defer release()
	config := fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":%q,"models":["demo"]}}}`, srv.URL+"/v1")
	if err := home.Atomic(root, "models.json", []byte(config)); err != nil {
		t.Fatal(err)
	}
	accounts, err := model.List(context.Background(), root)
	if err != nil || len(accounts) != 1 || !model.ValidBinding(accounts[0].Binding) {
		t.Fatalf("model binding unavailable: %v", err)
	}

	v := agentsTestStart(t, host.Engine, "progress")
	p := agentsTestOpen(t, host, Request{Op: "open"})
	if len(p.Actions) != 1 || p.Actions[0].Op != "inspect" || !strings.Contains(p.Text, "0/2 model attempts started") {
		t.Fatalf("pending agent unavailable: %s, %v", p.Text, p.Actions)
	}
	selectAgent := Request{Op: "inspect", Key: p.Actions[0].Key}
	if details := agentsTestOpen(t, host, selectAgent); !strings.Contains(details.Text, "Awaiting model authorization") {
		t.Fatalf("unexpected pending agent: %q", details.Text)
	}

	type modelResult struct {
		view engine.View
		err  error
	}
	done := make(chan modelResult, 1)
	go func() {
		view, err := host.Engine.Model(policy.Operator, v.ID, engine.ModelRequest{
			TaskID: v.Task.ID, Seq: v.Task.Model.Seq, Binding: accounts[0].Binding, MaxTurns: 2, CommandID: "turn",
		})
		done <- modelResult{view, err}
	}()
	select {
	case <-secondTurn:
	case r := <-done:
		t.Fatalf("agent finished before its second turn: %v, %+v", r.err, r.view.Task)
	case <-time.After(3 * time.Second):
		t.Fatal("agent did not reach second turn")
	}
	if p = agentsTestOpen(t, host, selectAgent); !strings.Contains(p.Text, "Model turn in progress") ||
		!strings.Contains(p.Text, "2 of 2") || !strings.Contains(p.Text, "Latest observation: calculate") {
		t.Fatalf("in-flight progress missing: %q", p.Text)
	}
	release()
	r := <-done
	if r.err != nil || r.view.Task.Model == nil || r.view.Task.Phase != "answer" {
		t.Fatalf("agent did not reach answer review: %v, %+v", r.err, r.view.Task)
	}
	if p = agentsTestOpen(t, host, selectAgent); !strings.Contains(p.Text, "Awaiting final answer review") ||
		!strings.Contains(p.Text, "Draft (not accepted)") || !strings.Contains(p.Text, "[Preview truncated]") {
		t.Fatalf("draft status or answer preview missing: %.300s", p.Text)
	}
	if _, err = host.Engine.ReviewAgent(policy.Operator, v.ID, engine.AgentReview{
		TaskID: v.Task.ID, Seq: r.view.Task.Model.Seq, Decision: "accept", CommandID: "accept",
	}); err != nil {
		t.Fatal(err)
	}

	host.Engine.Stop()
	host.Engine.Wait()
	reopened, err := engine.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { reopened.Stop(); reopened.Wait() }()
	for _, e := range []*engine.Engine{host.Engine, reopened} {
		h := Host{Root: root, Engine: e}
		p = agentsTestOpen(t, h, Request{Op: "open"})
		if len(p.Actions) != 2 || !strings.Contains(p.Text, "Active agents: 1") ||
			!strings.HasSuffix(p.Actions[0].Key, "/second") || p.Actions[1].Key != selectAgent.Key {
			t.Fatalf("previous result and new active step were not distinguished: %s, %v", p.Text, p.Actions)
		}
		p = agentsTestOpen(t, h, selectAgent)
		if !strings.Contains(p.Text, "Status: Completed") || !strings.Contains(p.Text, "Result\nresult") ||
			!strings.Contains(p.Text, "[Preview truncated]") || strings.ContainsAny(p.Text, "\x1b\x00") || strings.Contains(p.Text, "unshown-tail") {
			t.Fatalf("completed output escaped safe preview bounds or was lost: %.300s", p.Text)
		}
	}
}

func TestAgentsMonitorPageAndStaleSelection(t *testing.T) {
	host, _ := agentsTestEngine(t)
	ids := make(map[string]bool)
	for i := range 50 {
		v := agentsTestStart(t, host.Engine, fmt.Sprintf("start-%d", i))
		ids[v.ID+"/first"] = true
	}
	p := agentsTestOpen(t, host, Request{Op: "open"})
	seen := make(map[string]bool)
	var next Request
	for {
		var more Request
		for _, action := range p.Actions {
			switch action.Op {
			case "inspect":
				if !ids[action.Key] || seen[action.Key] {
					t.Fatalf("agent listed twice or did not exist: %+v", action)
				}
				seen[action.Key] = true
			case "active":
				more = Request{Op: action.Op, Key: action.Key}
			}
		}
		if more.Op == "" {
			break
		}
		if more == next {
			t.Fatalf("active page did not advance: %+v", more)
		}
		next = more
		p = agentsTestOpen(t, host, more)
	}
	if len(seen) != len(ids) || next.Op == "" {
		t.Fatalf("could not page through all agents: saw %d of %d", len(seen), len(ids))
	}
	cancel, _, _ := strings.Cut(next.Key, "/")
	if _, err := host.Engine.Cancel(policy.Operator, cancel, engine.CancelRequest{TaskID: cancel, CommandID: "stop"}); err != nil {
		t.Fatal(err)
	}
	p = agentsTestOpen(t, host, next)
	if !strings.Contains(p.Text, "Active agents: 49") || !strings.Contains(p.Text, "Results from recent runs") {
		t.Fatalf("vanished cursor did not return to list with cancelled outcome: %q", p.Text)
	}
	p = agentsTestOpen(t, host, Request{Op: "inspect", Key: next.Key})
	if !strings.Contains(p.Text, "Status: Cancelled") {
		t.Fatalf("cancelled selection could not be inspected: %q", p.Text)
	}
	p = agentsTestOpen(t, host, Request{Op: "inspect", Key: cancel + "/second"})
	if !strings.Contains(p.Text, "no longer active") {
		t.Fatalf("unreached agent step was exposed: %q", p.Text)
	}
	for _, req := range []Request{
		{Op: "inspect", Key: "../../runs"}, {Op: "inspect", Key: next.Key, Input: "change"},
		{Op: "open", Key: next.Key}, {Op: "cancel", Key: next.Key},
	} {
		if _, err := agentsPlugin.Open(t.Context(), host, req); err == nil {
			t.Fatalf("accepted unsupported or malformed agent operation: %+v", req)
		}
	}

	for key := range ids {
		if key == next.Key {
			continue
		}
		run, _, _ := strings.Cut(key, "/")
		if _, err := host.Engine.Cancel(policy.Operator, run, engine.CancelRequest{TaskID: run, CommandID: "stop"}); err != nil {
			t.Fatal(err)
		}
	}
	p = agentsTestOpen(t, host, Request{Op: "open"})
	if len(p.Actions) == 0 || len(p.Actions) >= len(ids) || !strings.Contains(p.Text, "Active agents: 0") {
		t.Fatalf("cancelled agents did not move to bounded results: %q", p.Text)
	}
	for _, action := range p.Actions {
		delete(ids, action.Key)
	}
	for key := range ids {
		p = agentsTestOpen(t, host, Request{Op: "inspect", Key: key})
		if !strings.Contains(p.Text, "no longer active") {
			t.Fatalf("evicted result remained available: %q", p.Text)
		}
		break
	}
}
