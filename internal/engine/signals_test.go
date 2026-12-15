package engine

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"tuktuk/internal/home"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

const operator = policy.Operator

var deadline = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

func signalEngine(t *testing.T, now *time.Time) (*os.Root, *Engine) {
	t.Helper()
	root, e := setup(t)
	e.now = func() time.Time { return *now }
	return root, e
}
func workflow(t *testing.T, e *Engine, start string, until time.Time) {
	t.Helper()
	prefix := ""
	switch start {
	case "branch":
		prefix = `{"id":"branch","type":"branch","field":"path","equals":true,"onTrue":"wait","onFalse":"other"},{"id":"other","type":"approval","prompt":"Other?","onApprove":"yes"},`
	case "review":
		prefix = `{"id":"review","type":"approval","prompt":"Review?","onApprove":"wait"},`
	}
	raw := fmt.Sprintf(`{"version":1,"id":"flow","start":%q,"steps":[%s{"id":"wait","type":"signal","signal":"received","key":"order","onSignal":"yes","until":%q,"onTimeout":"no"},{"id":"yes","type":"end"},{"id":"no","type":"end"}]}`, start, prefix, until.UTC().Format(time.RFC3339Nano))
	if err := home.Atomic(e.root, "workflows/flow.json", []byte(raw)); err != nil {
		t.Fatal(err)
	}
}
func startWait(t *testing.T, e *Engine, id string) View {
	t.Helper()
	v, err := e.Start(operator, Start{"flow", []byte(`{}`), id})
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func delivery(id string) SignalRequest {
	return SignalRequest{TaskID: id, Signal: "received", Key: "order", Version: 1, Value: jsontext.Value(`{"z":9007199254740993,"a":"private-data"}`), CommandID: "send"}
}
func outcome(t *testing.T, e *Engine, id, step string) {
	t.Helper()
	v, _, err := e.Snapshot(id, 0)
	if err != nil || v.Status != "completed" || v.Task.StepID != step {
		t.Fatal(v.Task, err)
	}
	raw, err := json.Marshal(v)
	if err != nil || bytes.Contains(raw, []byte("private-data")) {
		t.Fatal("unredacted snapshot", err)
	}
	if bytes.Count(raw, []byte(`"kind":"signal.consumed"`))+bytes.Count(raw, []byte(`"kind":"signal.timeout"`)) != 1 {
		t.Fatal("expected exactly one outcome")
	}
}
func TestEarlyBeforeBranch(t *testing.T) {
	for _, selected := range []bool{true, false} {
		now := deadline.Add(-time.Second)
		root, e := signalEngine(t, &now)
		workflow(t, e, "branch", deadline)
		// Stop at the same published boundary as Start, before the first claim.
		input := jsontext.Value(fmt.Sprintf(`{"path":%t}`, selected))
		hash, err := digest("flow", input)
		if err != nil {
			t.Fatal(err)
		}
		r, err := e.create(command{operator, "start"}, "flow", hash, input)
		if err != nil {
			t.Fatal(err)
		}
		e.runs[r.ID] = r
		c := delivery(r.ID)
		result, v, err := e.Signal(operator, r.ID, c)
		if err != nil || result != "delivered" || v.Task.StepID != "branch" {
			t.Fatal(v.Task, err)
		}
		now = deadline.Add(time.Hour)
		e, err = open(root, e.now)
		if err != nil {
			t.Fatal(err)
		}
		if selected {
			outcome(t, e, r.ID, "yes")
		} else {
			v, _, err = e.Snapshot(r.ID, 0)
			if err != nil || v.Approval == nil || v.Approval.StepID != "other" {
				t.Fatal(v.Task, err)
			}
		}
		c.Value = []byte(`{ "a":"private-data", "z":9007199254740993 }`)
		if result, _, err := e.Signal(operator, r.ID, c); err != nil || result != "duplicate" {
			t.Fatal(result, err)
		}
		c.Value = []byte(`{"a":"private-data","z":9007199254740992}`)
		if _, _, err := e.Signal(operator, r.ID, c); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
		c.CommandID = "fresh"
		if _, _, err := e.Signal(operator, r.ID, c); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
	}
}
func TestSleepingReceiptCrash(t *testing.T) {
	now := deadline.Add(-time.Nanosecond)
	root, e := signalEngine(t, &now)
	workflow(t, e, "wait", deadline)
	v := startWait(t, e, "first")
	r := e.lookup(v.ID)
	c := delivery(v.ID)
	s := &signalData{Name: c.Signal, Key: c.Key, Version: 1, Actor: operator, CommandID: c.CommandID, Value: c.Value}
	hash, err := s.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	_, active, err := e.receive(r, r.tasks[0], s, hash)
	r.mu.Unlock()
	if err != nil || !active {
		t.Fatal(err)
	}
	now = deadline
	for range 2 {
		e, err = open(root, e.now)
		if err != nil {
			t.Fatal(err)
		}
		outcome(t, e, r.ID, "yes")
	}
	if result, _, err := e.Signal(operator, v.ID, c); err != nil || result != "duplicate" {
		t.Fatal(result, err)
	}
}
func TestSignalDuringApproval(t *testing.T) {
	now := deadline.Add(-time.Hour)
	root, e := signalEngine(t, &now)
	workflow(t, e, "review", deadline)
	v := startWait(t, e, "first")
	other := startWait(t, e, "other")
	_, got, err := e.Signal(operator, v.ID, delivery(v.ID))
	if err != nil || *got.Approval != *v.Approval {
		t.Fatal(err)
	}
	now = deadline
	if _, _, err := e.Signal(operator, other.ID, delivery(other.ID)); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	e, err = open(root, e.now)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{v.ID: "yes", other.ID: "no"} {
		if _, err := e.Decide(operator, id, Decision{id, "review", 2, "approve", "ok"}); err != nil {
			t.Fatal(err)
		}
		outcome(t, e, id, want)
	}
}
func TestConcurrentSignals(t *testing.T) {
	for _, offset := range []time.Duration{-1, 0} {
		now := deadline.Add(-time.Second)
		_, e := signalEngine(t, &now)
		workflow(t, e, "wait", deadline)
		v := startWait(t, e, "start")
		now = deadline.Add(offset)
		var wg sync.WaitGroup
		results := make(chan SignalResult, 12)
		for i := range 12 {
			wg.Go(func() {
				c := delivery(v.ID)
				if i%2 == 1 {
					c.CommandID = "other"
				}
				result, _, err := e.Signal(operator, v.ID, c)
				if err != nil && !errors.Is(err, ErrConflict) {
					t.Error(err)
				}
				results <- result
			})
		}
		wg.Go(func() { e.tick(t.Context()) })
		wg.Wait()
		close(results)
		counts := map[SignalResult]int{}
		for result := range results {
			counts[result]++
		}
		if offset < 0 {
			if counts["delivered"] != 1 || counts["duplicate"] != 5 || counts[""] != 6 {
				t.Fatal(counts)
			}
			outcome(t, e, v.ID, "yes")
		} else {
			if counts[""] != 12 {
				t.Fatal(counts)
			}
			outcome(t, e, v.ID, "no")
		}
	}
}
func TestDeadlineRecovery(t *testing.T) {
	now := deadline.Add(-time.Hour)
	root, e := signalEngine(t, &now)
	workflow(t, e, "wait", deadline)
	first := startWait(t, e, "first")
	earlier := deadline.Add(-time.Minute)
	workflow(t, e, "wait", earlier)
	second := startWait(t, e, "second")
	if !e.tick(t.Context()).Equal(earlier) {
		t.Fatal("earlier wait not scheduled")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); e.RunTimers(ctx) }()
	cancel()
	<-done
	now = deadline
	e, err := open(root, e.now)
	if err != nil {
		t.Fatal(err)
	}
	outcome(t, e, first.ID, "no")
	outcome(t, e, second.ID, "no")
	outcome(t, e, startWait(t, e, "past").ID, "no")
}
func TestSignalValidation(t *testing.T) {
	now := deadline.Add(-time.Hour)
	_, e := signalEngine(t, &now)
	workflow(t, e, "wait", deadline)
	v := startWait(t, e, "first")
	c := delivery(v.ID)
	if _, _, err := e.Signal("guest", v.ID, c); !errors.Is(err, policy.ErrDenied) {
		t.Fatal(err)
	}
	for _, value := range []string{"null", "[]", `{"x":1,"x":2}`, `{"x":"` + strings.Repeat("a", plan.MaxInput-7) + `"}`} {
		c.Value = []byte(value)
		if _, _, err := e.Signal(operator, v.ID, c); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
	c.Value = []byte(`{"x":"` + strings.Repeat("a", plan.MaxInput-8) + `"}`)
	if _, _, err := e.Signal(operator, v.ID, c); err != nil {
		t.Fatal(err)
	}
	outcome(t, e, v.ID, "yes")
}

func TestTimerRescheduleAndJoin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, e := setup(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() { defer close(done); e.RunTimers(ctx) }()
		workflow(t, e, "wait", time.Now().Add(time.Hour))
		later := startWait(t, e, "later")
		synctest.Wait()
		workflow(t, e, "wait", time.Now().Add(time.Minute))
		early := startWait(t, e, "early")
		time.Sleep(time.Minute)
		synctest.Wait()
		outcome(t, e, early.ID, "no")
		cancel()
		<-done
		time.Sleep(time.Hour)
		v, _, err := e.Snapshot(later.ID, len(later.Events))
		if err != nil || len(v.Events) != 0 || v.Task.State != "sleeping" {
			t.Fatal("timer advanced after shutdown", v.Task, err)
		}
	})
}

func TestAbandonedSignalAndCommandScope(t *testing.T) {
	now := deadline.Add(-time.Hour)
	_, e := signalEngine(t, &now)
	workflow(t, e, "branch", deadline)
	v, err := e.Start(operator, Start{"flow", []byte(`{"path":false}`), "start"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.Signal(operator, v.ID, delivery(v.ID)); !errors.Is(err, ErrConflict) {
		t.Fatal("accepted new receipt for abandoned path", err)
	}
	workflow(t, e, "wait", deadline)
	for _, id := range []string{"send", "another"} {
		v := startWait(t, e, id)
		if result, _, err := e.Signal(operator, v.ID, delivery(v.ID)); err != nil || result != "delivered" {
			t.Fatal("unrelated command interfered with delivery", result, err)
		}
	}
}

func TestEmptyReceiptAcrossTwoWaits(t *testing.T) {
	root, e := setup(t)
	const flow = `{"version":1,"id":"flow","start":"one","steps":[{"id":"one","type":"signal","signal":"received","key":"order","onSignal":"two"},{"id":"two","type":"signal","signal":"received","key":"invoice","onSignal":"end"},{"id":"end","type":"end"}]}`
	if err := home.Atomic(root, "workflows/flow.json", []byte(flow)); err != nil {
		t.Fatal(err)
	}
	v := startWait(t, e, "start")
	c := delivery(v.ID)
	c.Value = []byte(`{}`)
	_, v, err := e.Signal(operator, v.ID, c)
	if err != nil || v.Task.State != "sleeping" || v.Task.StepID != "two" || v.Task.Until != "" {
		t.Fatal(v.Task, err)
	}
	e, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if result, _, err := e.Signal(operator, v.ID, c); result != "duplicate" || err != nil {
		t.Fatal(result, err)
	}
	c.Key = "invoice"
	if _, _, err := e.Signal(operator, v.ID, c); !errors.Is(err, ErrConflict) {
		t.Fatal("command reused on another key", err)
	}
	c.CommandID = "next"
	if _, got, err := e.Signal(operator, v.ID, c); err != nil || got.Status != "completed" {
		t.Fatal(got.Task, err)
	}
}
