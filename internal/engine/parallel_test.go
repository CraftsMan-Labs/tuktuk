package engine_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/policy"
)

const actor = policy.Operator
const two = `{"version":1,"id":"parallel","start":"split","steps":[
 {"id":"split","type":"parallel","children":["left","right"],"join":"allSettled","next":"done"},
 {"id":"left","type":"approval","prompt":"Left?","onApprove":"l"},
 {"id":"right","type":"approval","prompt":"Right?","onApprove":"r"},
 {"id":"l","type":"end"},{"id":"r","type":"end"},{"id":"done","type":"end"}]}`
const nested = `{"version":1,"id":"parallel","start":"outer","steps":[
 {"id":"outer","type":"parallel","children":["inner","right"],"join":"allSettled","next":"done"},
 {"id":"inner","type":"parallel","children":["first","second"],"join":"any","next":"childEnd"},
 {"id":"first","type":"approval","prompt":"First?","onApprove":"a"},
 {"id":"second","type":"signal","signal":"ready","key":"case","onSignal":"b"},
 {"id":"right","type":"approval","prompt":"Right?","onApprove":"r"},
 {"id":"childEnd","type":"end"},{"id":"a","type":"end"},{"id":"b","type":"end"},
 {"id":"r","type":"end"},{"id":"done","type":"end"}]}`

func fresh(t *testing.T) *os.Root {
	t.Helper()
	r, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func reopen(t *testing.T, root *os.Root) *engine.Engine {
	t.Helper()
	e, err := engine.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func start(t *testing.T, doc string) (*os.Root, *engine.Engine, engine.View) {
	t.Helper()
	root := fresh(t)
	e := reopen(t, root)
	if err := home.Atomic(root, "workflows/parallel.json", []byte(doc)); err != nil {
		t.Fatal(err)
	}
	v, err := e.Start(actor, engine.Start{PlanID: "parallel", Input: []byte(`{}`), CommandID: "start"})
	if err != nil {
		t.Fatal(err)
	}
	return root, e, v
}

func snapshot(t *testing.T, e *engine.Engine, id string) engine.View {
	t.Helper()
	v, _, err := e.Snapshot(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func task(t *testing.T, v engine.View, id string) engine.Task {
	t.Helper()
	for _, item := range v.Tasks {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("missing task %s in %+v", id, v.Tasks)
	return engine.Task{}
}

func decision(t *testing.T, v engine.View, id, choice string) engine.Decision {
	t.Helper()
	a := task(t, v, id).Approval
	if a == nil {
		t.Fatalf("%s missing approval", id)
	}
	return engine.Decision{RunID: v.ID, StepID: a.StepID, ApprovalSeq: a.ApprovalSeq, Decision: choice, CommandID: id + "-decision"}
}

func TestParallelJoinPolicies(t *testing.T) {
	for _, join := range []string{"allSettled", "any", "failFast"} {
		t.Run(join, func(t *testing.T) {
			root, e, v := start(t, strings.Replace(two, "allSettled", join, 1))
			if v.Status != "pending" || len(v.Tasks) != 3 || v.Tasks[0].ID != v.ID || v.Approval != nil || v.Task.Phase != "join" {
				t.Fatal(v.Tasks)
			}
			left, right := decision(t, v, "c-left", "approve"), decision(t, v, "c-right", "reject")
			bad := left
			bad.ApprovalSeq = right.ApprovalSeq
			if _, err := e.Decide(actor, v.ID, bad); !errors.Is(err, engine.ErrConflict) {
				t.Fatal("crossed approvals", err)
			}
			if _, err := e.Decide(actor, v.ID, right); err != nil {
				t.Fatal(err)
			}
			e = reopen(t, root)
			v = snapshot(t, e, v.ID)
			if task(t, v, "c-right").State != "rejected" {
				t.Fatal(v.Tasks)
			}
			if join == "failFast" {
				if v.Status != "rejected" || task(t, v, "c-left").State != "cancelled" {
					t.Fatal(v.Tasks)
				}
				if _, err := e.Decide(actor, v.ID, left); !errors.Is(err, engine.ErrConflict) {
					t.Fatal(err)
				}
				return
			}
			if join == "any" && (v.Task.State != "completing" || v.Task.WinnerID != "c-right") {
				t.Fatal(v.Task)
			}
			if join == "allSettled" && v.Task.Phase != "join" {
				t.Fatal(v.Task)
			}
			v, err := e.Decide(actor, v.ID, left)
			if err != nil || v.Status != "completed" {
				t.Fatal(v.Tasks, err)
			}
			if join == "any" && v.Task.WinnerID != "c-right" {
				t.Fatal("winner changed", v.Task)
			}
		})
	}
}

func TestParallelScopeAndReceipts(t *testing.T) {
	root, e, v := start(t, nested)
	if task(t, v, "c-second").ParentID != "c-inner" {
		t.Fatal(v.Tasks)
	}
	c := engine.SignalRequest{TaskID: v.ID, Signal: "ready", Key: "case", Version: 1, CommandID: "delivery", Value: []byte(`{"secret":"private-marker"}`)}
	if _, _, err := e.Signal(actor, v.ID, c); err == nil {
		t.Fatal("root consumed a child's signal")
	}
	c.TaskID = "c-second"
	if _, _, err := e.Signal(actor, v.ID, c); err != nil {
		t.Fatal(err)
	}
	e = reopen(t, root)
	result, v, err := e.Signal(actor, v.ID, c)
	if result != "duplicate" || err != nil {
		t.Fatal(result, err)
	}
	data, err := json.Marshal(v)
	if err != nil || bytes.Contains(data, []byte("private-marker")) {
		t.Fatal("child value exposed", err)
	}
	if task(t, v, "c-inner").WinnerID != "c-second" {
		t.Fatal(v.Tasks)
	}
	cancel := engine.CancelRequest{TaskID: "c-inner", CommandID: "stop"}
	if _, err := e.Cancel("unknown", v.ID, cancel); !errors.Is(err, policy.ErrDenied) {
		t.Fatal(err)
	}
	v, err = e.Cancel(actor, v.ID, cancel)
	if err != nil {
		t.Fatal(err)
	}
	if task(t, v, "c-first").State != "cancelled" || task(t, v, "c-second").State != "completed" || task(t, v, "c-inner").State != "cancelled" {
		t.Fatal(v.Tasks)
	}
	v, err = e.Decide(actor, v.ID, decision(t, v, "c-right", "approve"))
	if err != nil || v.Status != "completed" {
		t.Fatal(v.Tasks, err)
	}
}

func TestEveryCancellationPrefix(t *testing.T) {
	root, e, v := start(t, nested)
	before := len(v.Events)
	got, err := e.Cancel(actor, v.ID, engine.CancelRequest{TaskID: v.ID, CommandID: "stop"})
	if err != nil || got.Status != "cancelled" {
		t.Fatal(got.Tasks, err)
	}
	path := "runs/" + v.ID + "/events.jsonl"
	data, err := root.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	offset, n := 0, 0
	for line := range bytes.Lines(data) {
		offset += len(line)
		n++
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			r := fresh(t)
			if err := home.Dir(r, "runs/"+v.ID); err != nil {
				t.Fatal(err)
			}
			if err := home.Atomic(r, path, data[:offset]); err != nil {
				t.Fatal(err)
			}
			state := snapshot(t, reopen(t, r), v.ID)
			if len(state.Tasks) != 5 {
				t.Fatal("missing or duplicate child", state.Tasks)
			}
			if n <= before {
				if state.Status != "pending" || task(t, state, "c-second").State != "sleeping" {
					t.Fatal(state.Tasks)
				}
			} else {
				for _, item := range state.Tasks {
					if item.State != "cancelled" || item.Approval != nil {
						t.Fatal("lost cancellation intent", item)
					}
				}
			}
			again := snapshot(t, reopen(t, r), v.ID)
			if len(again.Events) != len(state.Events) || again.Status != state.Status {
				t.Fatal("non-idempotent recovery")
			}
		})
	}
}

func TestSimultaneousApprovals(t *testing.T) {
	root, e, v := start(t, two)
	var wg sync.WaitGroup
	for _, id := range []string{"c-left", "c-right"} {
		d := decision(t, v, id, "approve")
		wg.Go(func() {
			if _, err := e.Decide(actor, v.ID, d); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	final := snapshot(t, reopen(t, root), v.ID)
	if final.Status != "completed" || task(t, final, "c-left").State != "completed" || task(t, final, "c-right").State != "completed" {
		t.Fatal(final.Tasks)
	}
}

func TestParallelDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		until := time.Now().UTC().Add(time.Hour)
		doc := strings.Replace(nested, `"onSignal":"b"`, fmt.Sprintf(`"onSignal":"b","until":%q,"onTimeout":"b"`, until.Format(time.RFC3339Nano)), 1)
		root, _, v := start(t, doc)
		e := reopen(t, root)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() { defer close(done); e.RunTimers(ctx) }()
		time.Sleep(time.Hour)
		synctest.Wait()
		cancel()
		<-done
		v = snapshot(t, reopen(t, root), v.ID)
		if task(t, v, "c-inner").WinnerID != "c-second" || task(t, v, "c-second").State != "completed" || task(t, v, "c-right").Approval == nil {
			t.Fatal(v.Tasks)
		}
	})
}

func TestCancelRace(t *testing.T) {
	root, e, v := start(t, nested)
	d := decision(t, v, "c-first", "approve")
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, err := e.Decide(actor, v.ID, d); err != nil && !errors.Is(err, engine.ErrConflict) {
			t.Error(err)
		}
	})
	wg.Go(func() {
		if _, err := e.Cancel(actor, v.ID, engine.CancelRequest{TaskID: v.ID, CommandID: "stop"}); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	got := snapshot(t, reopen(t, root), v.ID)
	if got.Status != "cancelled" {
		t.Fatal(got.Tasks)
	}
	for _, item := range got.Tasks {
		if item.Approval != nil || (item.State != "cancelled" && item.State != "completed") {
			t.Fatal(item)
		}
	}
	if _, _, err := e.Signal(actor, v.ID, engine.SignalRequest{TaskID: "c-second", Signal: "ready", Key: "case", Version: 1, CommandID: "late", Value: []byte(`{}`)}); !errors.Is(err, engine.ErrConflict) {
		t.Fatal(err)
	}
}

func TestSuccessiveForksRetainOwnership(t *testing.T) {
	const doc = `{"version":1,"id":"parallel","start":"first","steps":[
	{"id":"first","type":"parallel","children":["fast","slow"],"join":"any","next":"second"},
	{"id":"fast","type":"end"},
	{"id":"slow","type":"approval","prompt":"Slow?","onApprove":"s"},
	{"id":"s","type":"end"},
	{"id":"second","type":"parallel","children":["a","b"],"join":"allSettled","next":"done"},
	{"id":"a","type":"end"},{"id":"b","type":"end"},{"id":"done","type":"end"}]}`
	root, _, v := start(t, doc)
	e := reopen(t, root)
	v = snapshot(t, e, v.ID)
	if v.Task.State != "completing" || len(v.Tasks) != 5 || task(t, v, "c-b").State != "completed" {
		t.Fatal("second join incorrectly inherited first dependencies", v.Tasks)
	}
	final, err := e.Decide(actor, v.ID, decision(t, v, "c-slow", "approve"))
	if err != nil || final.Status != "completed" {
		t.Fatal(final.Tasks, err)
	}
}

func TestFailFastBranchFailure(t *testing.T) {
	doc := strings.Replace(two, "allSettled", "failFast", 1)
	doc = strings.Replace(doc, `"type":"approval","prompt":"Left?","onApprove":"l"`, `"type":"branch","field":"missing","equals":true,"onTrue":"l","onFalse":"l"`, 1)
	root, _, v := start(t, doc)
	v = snapshot(t, reopen(t, root), v.ID)
	if v.Status != "failed" || task(t, v, "c-right").State != "cancelled" || task(t, v, "c-left").State != "failed" {
		t.Fatal(v.Tasks)
	}
}

func TestParallelBranchBatches(t *testing.T) {
	var children, steps []string
	for i := range 16 {
		children = append(children, fmt.Sprintf(`"b%d"`, i))
		steps = append(steps, fmt.Sprintf(`{"id":"b%[1]d","type":"branch","field":"value","equals":1,"onTrue":"yes%[1]d","onFalse":"no%[1]d"},{"id":"yes%[1]d","type":"end"},{"id":"no%[1]d","type":"end"}`, i))
	}
	doc := fmt.Sprintf(`{"version":1,"id":"parallel","start":"fork","steps":[{"id":"fork","type":"parallel","children":[%s],"join":"allSettled","next":"end"},%s,{"id":"end","type":"end"}]}`, strings.Join(children, ","), strings.Join(steps, ","))
	root := fresh(t)
	e := reopen(t, root)
	if err := home.Atomic(root, "workflows/parallel.json", []byte(doc)); err != nil {
		t.Fatal(err)
	}
	v, err := e.Start(actor, engine.Start{PlanID: "parallel", Input: []byte(`{"value":1}`), CommandID: "batch"})
	if err != nil {
		t.Fatal(err)
	}
	v = snapshot(t, reopen(t, root), v.ID)
	if v.Status != "completed" || len(v.Tasks) != 17 {
		t.Fatal(v.Tasks)
	}
	for i, child := range v.Tasks[1:] {
		if child.State != "completed" || child.StepID != fmt.Sprintf("yes%d", i) {
			t.Fatal(child)
		}
	}
}
