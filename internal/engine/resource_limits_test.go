package engine

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tuktuk/internal/effect"
	"tuktuk/internal/home"
	"tuktuk/internal/policy"
	"tuktuk/internal/store"
)

func TestHomeQuotaBeforeCreationAndAfterRecovery(t *testing.T) {
	root, _ := setup(t)
	limits := func(memory, disk int64) {
		t.Helper()
		cfg := fmt.Sprintf(`{"version":1,"maxMemoryBytes":%d,"maxJournalBytes":%d}`, memory, disk)
		if err := home.Atomic(root, "limits.json", []byte(cfg)); err != nil {
			t.Fatal(err)
		}
	}
	const large = 1 << 40
	cmd := Start{"route", []byte(`{"priority":"low"}`), "first"}
	for _, pair := range [][2]int64{{1, large}, {large, 1}} {
		limits(pair[0], pair[1])
		e, err := Open(root)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.Start(policy.Operator, cmd); !errors.Is(err, store.ErrCapacity) {
			t.Fatalf("oversubscription %v: %v", pair, err)
		}
		if len(e.runs) != 0 || len(e.failedStarts) != 0 {
			t.Fatal("capacity rejection retained a run or retry key")
		}
	}
	limits(large, large)
	e, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.Start(policy.Operator, cmd)
	if err != nil || v.Status != "completed" {
		t.Fatal(v.Status, err)
	}
	stat, err := root.Stat("runs/" + v.ID + "/events.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	limits(large, stat.Size()-1)
	if _, err := Open(root); !errors.Is(err, store.ErrCapacity) {
		t.Fatal("recovery exceeded journal cap", err)
	}
	limits(large, stat.Size())
	e, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if old, err := e.Start(policy.Operator, cmd); err != nil || old.ID != v.ID {
		t.Fatal("duplicate charged again", err)
	}
	cmd.CommandID = "next"
	if _, err := e.Start(policy.Operator, cmd); !errors.Is(err, store.ErrCapacity) {
		t.Fatal("restart reset quota", err)
	}
	limits(1, large)
	if _, err := Open(root); !errors.Is(err, store.ErrCapacity) {
		t.Fatal("replay ignored memory admission", err)
	}
}

func TestRunDeadlineWinsOverHumanWait(t *testing.T) {
	now := deadline
	root, e := signalEngine(t, &now)
	const doc = `{"version":1,"id":"flow","maxExecutionSeconds":10,"start":"ask","steps":[
		{"id":"ask","type":"approval","prompt":"Proceed?","onApprove":"done"},
		{"id":"done","type":"end"}]}`
	if err := home.Atomic(root, "workflows/flow.json", []byte(doc)); err != nil {
		t.Fatal(err)
	}
	v := startWait(t, e, "approval")
	due := now.Add(10 * time.Second)
	if v.Approval == nil || v.ExecutionDeadline != due || e.tick(t.Context()) != due {
		t.Fatal("missing approval deadline", v)
	}
	r := e.lookup(v.ID)
	task := r.tasks[0]
	if _, ok := r.expected(task, task.expiration(due.Add(-time.Nanosecond))); ok {
		t.Fatal("replay accepted an early expiry")
	}
	now = due
	decision := Decision{v.ID, task.StepID, task.approval, "approve", "late"}
	if _, err := e.Decide(operator, v.ID, decision); !errors.Is(err, ErrConflict) {
		t.Fatal("consent at the deadline took effect", err)
	}
	e.tick(t.Context())
	assertCancelled := func(current *Engine) {
		t.Helper()
		snapshot, _, err := current.Snapshot(v.ID, 0)
		if err != nil || snapshot.Status != "cancelled" || snapshot.Approval != nil {
			t.Fatal(snapshot, err)
		}
	}
	assertCancelled(e)
	restarted, err := open(root, func() time.Time { return deadline })
	if err != nil {
		t.Fatal(err)
	}
	assertCancelled(restarted)
}

func TestExpiredUnmatchedWriteStillRequiresReconciliation(t *testing.T) {
	root, e := setup(t)
	var requests atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer receiver.Close()
	target := effect.Target{URL: receiver.URL + "/notify", Strategy: "verify"}
	writeReviewGrant(t, root, target.URL, "")
	r := createEffectRun(t, e, strings.Replace(effectWorkflow, `"version":1`, `"version":1,"maxExecutionSeconds":1`, 1))
	task := r.tasks[0]
	intent := effectIntent(r.ID, task.ID, r.plan.Steps[task.StepID], target, e.now())
	commitEffectPrefix(t, e, r, task.effectStart(&intent))
	clock := func() time.Time { return r.Created.Add(time.Second) }
	restarted, err := open(root, clock)
	if err != nil {
		t.Fatal(err)
	}
	pending, _, err := restarted.Snapshot(r.ID, 0)
	if err != nil || pending.Task.Phase != "reconcile" || pending.Task.IntentSeq != task.intentSeq || requests.Load() != 0 {
		t.Fatalf("recovery contacted the receiver or lost evidence: %+v, calls=%d err=%v", pending.Task, requests.Load(), err)
	}
	v, err := restarted.Resolve(policy.Operator, r.ID, ResolveRequest{task.ID, task.intentSeq, "applied", "confirmed"})
	if err != nil || v.Status != "cancelled" {
		t.Fatal(v.Status, err)
	}
	restarted, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	v, _, err = restarted.Snapshot(r.ID, 0)
	if err != nil || v.Status != "cancelled" || requests.Load() != 0 {
		t.Fatal("expiry changed on clock rollback", v.Status, err)
	}
}
