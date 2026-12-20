package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tuktuk/internal/home"
	"tuktuk/internal/policy"
)

func TestSharedExecutionCapacityAndJoinCancellation(t *testing.T) {
	const effectStep = `{"id":"send","type":"effect","action":"notify","body":{"probe":true},"next":"sent"},{"id":"sent","type":"end"}`
	const approvalStep = `{"id":"review","type":"approval","prompt":"Continue?","onApprove":"done"},{"id":"done","type":"end"}`
	plans := map[string]string{
		"send": `{"version":1,"id":"send","start":"send","steps":[` + effectStep + `]}`,
		"wait": `{"version":1,"id":"wait","start":"review","steps":[` + approvalStep + `]}`,
		"join": `{"version":1,"id":"join","start":"split","steps":[{"id":"split","type":"parallel","children":["send","review"],"join":"allSettled","next":"final"},` + effectStep + `,` + approvalStep + `,{"id":"final","type":"end"}]}`,
	}
	type request struct{ finish, aborted chan struct{} }
	requests := make(chan request, maxActiveWork+1)
	release := make(chan struct{})
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		call := request{make(chan struct{}), make(chan struct{})}
		requests <- call
		select {
		case <-call.finish:
			w.WriteHeader(http.StatusNoContent)
		case <-r.Context().Done():
			close(call.aborted)
		case <-release:
		}
	}))
	defer receiver.Close()
	defer close(release)
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	e, err := OpenContext(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		e.Stop()
		e.Wait()
	}()
	for id, document := range plans {
		if err := home.Atomic(root, "workflows/"+id+".json", []byte(document)); err != nil {
			t.Fatal(err)
		}
	}
	if err := home.Atomic(root, "effects.json", []byte(fmt.Sprintf(`{"notify":{"url":%q,"strategy":"manual"}}`, receiver.URL+"/notify"))); err != nil {
		t.Fatal(err)
	}

	deadline, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	type result struct {
		view View
		err  error
	}
	start := func(plan, id string) <-chan result {
		done := make(chan result, 1)
		go func() {
			v, err := e.Start(policy.Operator, Start{PlanID: plan, CommandID: id, Input: []byte(`{}`)})
			done <- result{v, err}
		}()
		return done
	}
	readResult := func(done <-chan result, operation string) View {
		t.Helper()
		select {
		case got := <-done:
			if got.err != nil {
				t.Fatalf("%s: %v", operation, got.err)
			}
			return got.view
		case <-deadline.Done():
			t.Fatalf("%s could not finish under load", operation)
			return View{}
		}
	}
	readRequest := func() request {
		t.Helper()
		select {
		case call := <-requests:
			return call
		case <-deadline.Done():
			t.Fatal("work did not start after a slot opened")
			return request{}
		}
	}
	lookupClaim := func(id string) string {
		t.Helper()
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			e.mu.RLock()
			r := e.starts[command{policy.Operator, id}]
			e.mu.RUnlock()
			if r != nil {
				r.mu.Lock()
				claim := r.activeWork[r.byID["c-send"]] != nil
				r.mu.Unlock()
				if claim {
					return r.ID
				}
			}
			select {
			case <-ticker.C:
			case <-deadline.Done():
				t.Fatal("effect did not queue behind saturated slots")
			}
		}
	}
	stop := func(id string) View {
		done := make(chan result, 1)
		go func() {
			v, err := e.Cancel(policy.Operator, id, CancelRequest{TaskID: id, CommandID: "stop"})
			done <- result{v, err}
		}()
		return readResult(done, "stop at join")
	}

	var first <-chan result
	var firstCall request
	for i := range maxActiveWork {
		run := start("send", fmt.Sprintf("hold-%d", i))
		call := readRequest()
		if i == 0 {
			first, firstCall = run, call
		}
	}
	if v := readResult(start("wait", "human"), "human wait"); v.Task.Phase != "approval" {
		t.Fatalf("waiting for input took an active slot: %+v", v.Task)
	}
	queued := start("join", "queued")
	queuedID := lookupClaim("queued")
	if v := stop(queuedID); v.Status != "cancelled" {
		t.Fatalf("queued effect interfered with cancellation: %+v", v.Tasks)
	}
	if v := readResult(queued, "queued run"); v.Status != "cancelled" {
		t.Fatalf("queued run did not observe stop: %+v", v.Tasks)
	}
	select {
	case <-requests:
		t.Fatal("cancelled queued effect reached the receiver")
	default:
	}

	inFlight := start("join", "next")
	id := lookupClaim("next")
	close(firstCall.finish)
	if v := readResult(first, "released run"); v.Status != "completed" {
		t.Fatalf("confirmed dispatch did not finish: %+v", v.Task)
	}
	call := readRequest()
	if v := stop(id); v.Status != "pending" {
		t.Fatalf("in-flight stop lost the pending reconciliation: %+v", v.Tasks)
	}
	select {
	case <-call.aborted:
	case <-deadline.Done():
		t.Fatal("stop did not interrupt the in-flight effect")
	}
	v := readResult(inFlight, "interrupted run")
	var intent int
	for _, child := range v.Tasks {
		if child.ID == "c-send" && child.Phase == "reconcile" {
			intent = child.IntentSeq
		}
	}
	if intent == 0 {
		t.Fatalf("interrupted action lost the exact dispatched intent: %+v", v.Tasks)
	}

	start("send", "refill")
	readRequest()
	resolved := make(chan result, 1)
	go func() {
		v, err := e.Resolve(policy.Operator, id, ResolveRequest{TaskID: "c-send", IntentSeq: intent, Resolution: "applied", CommandID: "confirmed"})
		resolved <- result{v, err}
	}()
	if v := readResult(resolved, "reconciliation"); v.Status != "cancelled" {
		t.Fatalf("reconciliation did not complete the stop: %+v", v.Tasks)
	}
}
