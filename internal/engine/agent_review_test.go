package engine_test

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/policy"
	"tuktuk/internal/store"
)

func reviewedAgent(t *testing.T, doc, draft string) (*os.Root, *engine.Engine, engine.View, *atomic.Int32) {
	t.Helper()
	root := fresh(t)
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
			return
		}
		if posts.Add(1) == 1 {
			agentResponse(t, w, `{"final":`+string(mustModelJSON(t, draft))+`}`)
			return
		}
		body, _ := io.ReadAll(req.Body)
		if !bytes.Contains(body, []byte("show the sum")) || !bytes.Contains(body, []byte(draft)) {
			t.Error("provider did not receive the draft and feedback")
		}
		agentResponse(t, w, `{"final":"2 + 3 = 5"}`)
	}))
	t.Cleanup(srv.Close)
	configureModel(t, root, srv.URL)
	e, v := startAgent(t, root, strings.Replace(doc, `"maxTurns":2`, `"maxTurns":2,"reviewFinal":true`, 1))
	id := v.ID
	if v.Task.Phase == "join" {
		id = "c-ask"
	}
	p := task(t, v, id).Model
	c := engine.ModelRequest{TaskID: id, Seq: p.Seq, CommandID: "initial", Binding: modelBinding(t, root), MaxTurns: 2}
	v, err := e.Model(actor, v.ID, c)
	if err != nil || v.Status != "pending" {
		t.Fatal("draft did not park", v.Status, err)
	}
	d := task(t, v, id)
	if d.Output != nil || d.Phase != "answer" || !d.Model.Agent.ReviewFinal || d.Model.Agent.Draft != draft || posts.Load() != 1 {
		t.Fatal("draft published or lost", d)
	}
	return root, e, v, &posts
}

func TestUnknownAgentProtocolStopsRecovery(t *testing.T) {
	_, _, v, _ := reviewedAgent(t, boundedPlan, "five")
	const pin = `"agentProtocol":2`
	if !bytes.Contains(v.Events[0].Payload, []byte(pin)) {
		t.Fatal("new agent run did not pin protocol 2")
	}
	for _, invalid := range []string{"0", "null", "255"} {
		root := fresh(t)
		reopen(t, root)
		payload := v.Events[0].Payload
		payload = bytes.Replace(payload, []byte(pin), []byte(`"agentProtocol":`+invalid), 1)
		if _, err := store.Append(root, v.ID, nil, "run.created", payload); err != nil {
			t.Fatal(err)
		}
		if _, err := engine.Open(root); err == nil {
			t.Fatalf("scheduled a run with protocol %s", invalid)
		}
	}
}

func TestAgentReviewRecovery(t *testing.T) {
	root, _, v, posts := reviewedAgent(t, boundedPlan, "five")
	e := reopen(t, root)
	c := engine.AgentReview{TaskID: v.ID, Seq: v.Task.Model.Seq, CommandID: "return", Decision: "revise", Feedback: "show the sum"}
	if _, err := e.ReviewAgent("unknown", v.ID, c); !errors.Is(err, policy.ErrDenied) {
		t.Fatal("unauthorized review", err)
	}
	for _, invalid := range []string{"", "  ", "x\x00", "\xff", strings.Repeat("x", agent.MaxFeedbackBytes+1)} {
		bad := c
		bad.Feedback = invalid
		if _, err := e.ReviewAgent(actor, v.ID, bad); !errors.Is(err, engine.ErrInvalid) {
			t.Fatal("invalid feedback", err)
		}
	}
	pending, err := e.ReviewAgent(actor, v.ID, c)
	if err == nil && !strings.Contains(pending.Task.Model.Prompt, "not a callable tool") {
		t.Fatal("new run continued with the historical revision protocol")
	}
	if err != nil || pending.Task.Phase != "model" || pending.Task.Model.Agent.Turn != 2 || pending.Task.Model.Agent.Draft != "" {
		t.Fatal("expected fresh consent for remaining attempt", pending.Task, err)
	}
	e = reopen(t, root)
	dup, err := e.ReviewAgent(actor, v.ID, c)
	if err != nil || len(dup.Events) != len(v.Events)+1 || posts.Load() != 1 || dup.Task.Model.Prompt != pending.Task.Model.Prompt {
		t.Fatal("retry changed history or dispatched work", err)
	}
	changed := c
	changed.Feedback = "another request"
	if _, err := e.ReviewAgent(actor, v.ID, changed); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("command ID reused with different feedback", err)
	}
	p := pending.Task.Model
	resume := engine.ModelRequest{TaskID: v.ID, Seq: p.Seq, CommandID: "resume", Binding: strings.Repeat("0", 64), MaxTurns: 2}
	if _, err := e.Model(actor, v.ID, resume); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("revision allowed a changed provider", err)
	}
	resume.Binding = p.Binding
	last, err := e.Model(actor, v.ID, resume)
	if err != nil || last.Task.Phase != "answer" || last.Task.Model.Agent.Draft != "2 + 3 = 5" || last.Task.Output != nil {
		t.Fatal("revised draft skipped review", last.Task, err)
	}
	c.CommandID, c.Seq = "extra", last.Task.Model.Seq
	if _, err := e.ReviewAgent(actor, v.ID, c); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("last turn accepted a revision", err)
	}
	c.Decision, c.Feedback = "accept", ""
	for range 2 {
		out, err := e.ReviewAgent(actor, v.ID, c)
		if err != nil || out.Status != "completed" || out.Task.Output == nil || *out.Task.Output != "2 + 3 = 5" || posts.Load() != 2 {
			t.Fatal("acceptance did not preserve the reviewed answer", out.Task, err)
		}
		e = reopen(t, root)
	}
}

func TestAgentReviewLimitsAndRejection(t *testing.T) {
	root, e, v, posts := reviewedAgent(t, boundedPlan, strings.Repeat("x", agent.MaxPromptBytes-20))
	c := engine.AgentReview{TaskID: v.ID, Seq: v.Task.Model.Seq, CommandID: "review", Decision: "revise", Feedback: "show the sum"}
	if _, err := e.ReviewAgent(actor, v.ID, c); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("oversize continuation was committed", err)
	}
	c.Decision, c.Feedback = "reject", ""
	out, err := e.ReviewAgent(actor, v.ID, c)
	if err != nil || out.Status != "rejected" || out.Task.Output != nil || snapshot(t, reopen(t, root), v.ID).Status != "rejected" || posts.Load() != 1 {
		t.Fatal("rejection must remain possible without publishing a draft", err)
	}
}

func TestAgentReviewChildRace(t *testing.T) {
	root, e, v, posts := reviewedAgent(t, boundedFork, "five")
	c := engine.AgentReview{TaskID: v.ID, Seq: task(t, v, "c-ask").Model.Seq, CommandID: "feedback", Decision: "revise", Feedback: strings.Repeat("é", agent.MaxFeedbackBytes/2)}
	if _, err := e.ReviewAgent(actor, v.ID, c); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("parent reviewed a child draft", err)
	}
	c.TaskID = "c-ask"
	results := make(chan error, 2)
	for _, id := range []string{"a", "b"} {
		cmd := c
		cmd.CommandID = id
		go func() {
			_, err := e.ReviewAgent(actor, v.ID, cmd)
			results <- err
		}()
	}
	a, b := <-results, <-results
	if !(a == nil && errors.Is(b, engine.ErrConflict) || b == nil && errors.Is(a, engine.ErrConflict)) {
		t.Fatal("expected one committed revision", a, b)
	}
	out := snapshot(t, e, v.ID)
	if out.Task.Phase != "join" || out.Task.Output != nil || task(t, out, c.TaskID).Model.Agent.History[0].Feedback != c.Feedback {
		t.Fatal("feedback escaped the child or changed")
	}
	if _, err := e.Cancel(actor, v.ID, engine.CancelRequest{TaskID: v.ID, CommandID: "stop"}); err != nil {
		t.Fatal(err)
	}
	out = snapshot(t, reopen(t, root), v.ID)
	if out.Status != "cancelled" || task(t, out, c.TaskID).Model != nil || posts.Load() != 1 {
		t.Fatal("cancelled revision resumed", out.Task)
	}
}

func TestAgentReviewReplayRejectsSubstitution(t *testing.T) {
	root, _, v, _ := reviewedAgent(t, boundedPlan, "five")
	forged := v.Events[len(v.Events)-1].Payload
	forged = bytes.Replace(forged, []byte(`"agent.drafted"`), []byte(`"agent.completed"`), 1)
	forged = bytes.Replace(forged, []byte(`"to":{"state":"waiting","stepId":"ask","phase":"answer"}`),
		[]byte(`"to":{"state":"pending","stepId":"asked","phase":"execute"}`), 1)
	rejectForgedTransition(t, root, v, len(v.Events)-1, forged)
}

func rejectForgedTransition(t *testing.T, root *os.Root, v engine.View, index int, forged jsontext.Value) {
	t.Helper()
	path := "runs/" + v.ID + "/events.jsonl"
	data, err := root.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	prefix := v.Events[:index]
	if err := root.WriteFile(path, bytes.Join(bytes.SplitAfter(data, []byte{'\n'})[:len(prefix)], nil), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(root, v.ID, prefix, "task.transition", forged); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Open(root); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("replay allowed forged transition", err)
	}
}
