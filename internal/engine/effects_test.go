package engine

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/effect"
	"tuktuk/internal/home"
	"tuktuk/internal/policy"
	"tuktuk/internal/store"
)

const effectWorkflow = `{"version":1,"id":"effects","start":"send","steps":[
 {"id":"send","type":"effect","action":"notify","body":{"case":42},"next":"done"},
 {"id":"done","type":"end"}]}`

const parallelEffects = `{"version":1,"id":"effects","start":"split","steps":[
 {"id":"split","type":"parallel","children":["send","review"],"join":"failFast","next":"done"},
 {"id":"send","type":"effect","action":"notify","body":{"case":42},"next":"next"},
 {"id":"next","type":"effect","action":"notify","body":{},"next":"sent"},
 {"id":"review","type":"approval","prompt":"Continue?","onApprove":"approved"},
 {"id":"done","type":"end"},{"id":"sent","type":"end"},{"id":"approved","type":"end"}]}`

func createEffectRun(t *testing.T, e *Engine, workflow string) *run {
	t.Helper()
	if err := home.Atomic(e.root, "workflows/effects.json", []byte(workflow)); err != nil {
		t.Fatal(err)
	}
	input := []byte(`{}`)
	hash, err := digest("effects", input)
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := e.getOrCreate(command{policy.Operator, "start"}, "effects", hash, input, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func recordedEffect(e *Engine, r *run, task *task) change {
	grant := effect.Target{URL: "http://127.0.0.1:1/notify", Strategy: "manual"}
	i := effectIntent(r.ID, task.ID, r.plan.Steps[task.StepID], grant, e.now())
	return task.effectStart(&i)
}

func commitEffectPrefix(t *testing.T, e *Engine, r *run, changes ...change) {
	t.Helper()
	for _, c := range changes {
		if err := e.commit(r, c); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEffectReplayRejectsForgedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prefix int
		alter  func(*change)
	}{
		{"action", 0, func(c *change) { c.Effect.Action = "other" }},
		{"digest", 0, func(c *change) { c.Effect.Digest = strings.Repeat("0", 64) }},
		{"key", 0, func(c *change) { c.Effect.Key = strings.Repeat("0", 64) }},
		{"target", 0, func(c *change) { c.Effect.Target.URL = "http://192.0.2.1:1/notify" }},
		{"intent own sequence", 0, func(c *change) { c.IntentSeq = 7 }},
		{"outcome intent sequence", 1, func(c *change) { c.IntentSeq++ }},
		{"outcome target", 1, func(c *change) { c.Effect.Target.URL = "http://127.0.0.1:2/notify" }},
		{"outcome successor", 1, func(c *change) { c.To.StepID = "send" }},
		{"resolution actor", 2, func(c *change) { c.Actor = "not-operator" }},
		{"resolution without uncertainty", 1, func(c *change) {
			c.Kind, c.Actor, c.CommandID, c.Resolution = "effect.resolved", policy.Operator, "resolve", "applied"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, e := setup(t)
			r := createEffectRun(t, e, effectWorkflow)
			task := r.tasks[0]
			c := recordedEffect(e, r, task)
			s := r.plan.Steps[task.StepID]
			if tc.prefix > 0 {
				commitEffectPrefix(t, e, r, c)
				c = task.effectResult(s, true)
			}
			if tc.prefix > 1 {
				commitEffectPrefix(t, e, r, task.effectResult(s, false))
				c, _ = r.resolution(task, policy.Operator, ResolveRequest{task.ID, task.intentSeq, "applied", "resolve"})
			}
			tc.alter(&c)
			if _, err := store.Append(root, r.ID, snapshotEvents(t, e, r.ID), "task.transition", c); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(root); !errors.Is(err, ErrConflict) {
				t.Fatalf("Open accepted forged evidence or failed for an unrelated reason: %v", err)
			}
		})
	}
}

func TestEffectRecoveryRetainsReconciliationDuringStop(t *testing.T) {
	for _, test := range []struct{ name, status string }{
		{"cancel directly", "cancelled"},
		{"cancel ancestor", "cancelled"},
		{"fail fast", "rejected"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, e := setup(t)
			r := createEffectRun(t, e, parallelEffects)
			parent := r.tasks[0]
			commitEffectPrefix(t, e, r, parent.spawn(r.plan.Steps[parent.StepID]))
			task := r.byID["c-send"]
			commitEffectPrefix(t, e, r, recordedEffect(e, r, task))
			if test.name == "fail fast" {
				review := r.byID["c-review"]
				approval, _ := r.execute(review, nil)
				commitEffectPrefix(t, e, r, approval)
				commitEffectPrefix(t, e, r, r.decision(review, policy.Operator, "reject", "reject"))
			} else {
				target := task
				if test.name == "cancel ancestor" {
					target = parent
				}
				cancel, ok := r.cancelIntent(target, policy.Operator, "cancel")
				if !ok {
					t.Fatal("unable to cancel a nonterminal task with outstanding evidence")
				}
				commitEffectPrefix(t, e, r, cancel)
			}
			e, err := Open(root)
			if err != nil {
				t.Fatal(err)
			}
			v, _, err := e.Snapshot(r.ID, 0)
			if err != nil || v.Status != "pending" || v.Tasks[1].Phase != "reconcile" || v.Tasks[1].Effect == nil || v.Tasks[1].IntentSeq != task.intentSeq {
				t.Fatalf("cleanup discarded outstanding evidence: %+v, %v", v.Tasks, err)
			}
			// Direct child cancellation must not cancel sibling work.
			if test.name == "cancel directly" {
				a := v.Tasks[2].Approval
				if a == nil {
					t.Fatal("child cancellation discarded sibling approval")
				}
				if _, err := e.Decide(policy.Operator, r.ID, Decision{r.ID, a.StepID, a.ApprovalSeq, "approve", "approve"}); err != nil {
					t.Fatal(err)
				}
			}
			v, err = e.Resolve(policy.Operator, r.ID, ResolveRequest{task.ID, task.intentSeq, "applied", "resolve"})
			if err != nil || v.Status != test.status || v.Tasks[1].State != "cancelled" || v.Tasks[1].Effect != nil || v.Tasks[1].IntentSeq != 0 {
				t.Fatalf("cleanup did not follow resolution: %+v, %v", v.Tasks, err)
			}
			if _, err := Open(root); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestEffectMissingGrantFailureReplaysAfterGrantAdded(t *testing.T) {
	root, e := setup(t)
	if err := home.Atomic(root, "workflows/effects.json", []byte(effectWorkflow)); err != nil {
		t.Fatal(err)
	}
	v, err := e.Start(policy.Operator, Start{"effects", []byte(`{}`), "start"})
	if err != nil || v.Status != "failed" || v.Task.Effect != nil || len(v.Events) != 2 {
		t.Fatalf("missing grant created an intent or did not fail: %+v, %v", v, err)
	}
	grant := []byte(`{"notify":{"url":"http://127.0.0.1:1/notify","strategy":"manual"}}`)
	if err := home.Atomic(root, "effects.json", grant); err != nil {
		t.Fatal(err)
	}
	e, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	replayed, _, err := e.Snapshot(v.ID, 0)
	if err != nil || replayed.Status != "failed" || len(replayed.Events) != len(v.Events) {
		t.Fatalf("new grant changed a committed failure: %+v, %v", replayed, err)
	}
}

func TestEffectCommittedUncertaintyNeverRetries(t *testing.T) {
	root, _ := setup(t)
	var posts atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posts.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer receiver.Close()
	registry, err := json.Marshal(effect.Registry{"notify": {URL: receiver.URL + "/notify", Strategy: "idempotent", TTLSeconds: 300}})
	if err != nil {
		t.Fatal(err)
	}
	if err := home.Atomic(root, "effects.json", registry); err != nil {
		t.Fatal(err)
	}
	if err := home.Atomic(root, "workflows/effects.json", []byte(effectWorkflow)); err != nil {
		t.Fatal(err)
	}
	e, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.Start(policy.Operator, Start{"effects", []byte(`{}`), "start"})
	if err != nil || v.Status != "pending" || v.Task.Phase != "reconcile" || v.Task.IntentSeq != 2 || posts.Load() != 1 {
		t.Fatalf("500 was not parked after one POST: %+v, %v, posts=%d", v.Task, err, posts.Load())
	}
	e, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	request := ResolveRequest{v.ID, v.Task.IntentSeq, "notApplied", "resolve"}
	stale := request
	stale.IntentSeq++
	if _, err := e.Resolve(policy.Operator, v.ID, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale resolution: %v", err)
	}
	v, err = e.Resolve(policy.Operator, v.ID, request)
	if err != nil || v.Status != "failed" || v.Task.Effect != nil || posts.Load() != 1 {
		t.Fatalf("notApplied did not fail without retry: %+v, %v, posts=%d", v.Task, err, posts.Load())
	}
	if _, err := e.Resolve(policy.Operator, v.ID, request); !errors.Is(err, ErrConflict) {
		t.Fatalf("already resolved intent: %v", err)
	}
}

func TestAirGappedEffectsDenyNewAndPendingReviews(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "restricted")
	root, e := setup(t)
	var calls atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	writeReviewGrant(t, root, receiver.URL+"/notify", reviewGate)
	pending := startReviewWorkflow(t, e, effectWorkflow)
	approval := boundReview(t, pending.Task, "approve", "approve")

	t.Setenv("TUKTUK_PROFILE", "air-gapped")
	e, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Review(policy.Operator, pending.ID, approval); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale review after profile change: %v", err)
	}
	newRun, err := e.Start(policy.Operator, Start{"effects", []byte(`{}`), "offline"})
	if err != nil || newRun.Status != "failed" || newRun.Task.Effect != nil || newRun.Task.Review != nil {
		t.Fatalf("fresh effect was not denied before review or intent: %+v, %v", newRun.Task, err)
	}
	revoked, _, err := e.Snapshot(pending.ID, len(pending.Events))
	if err != nil || revoked.Status != "failed" || revoked.Task.Review != nil || revoked.Task.Effect != nil || len(revoked.Events) != 1 {
		t.Fatalf("pending review was not durably revoked: %+v, %v", revoked, err)
	}

	t.Setenv("TUKTUK_PROFILE", "connected")
	e, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{pending.ID, newRun.ID} {
		v, _, err := e.Snapshot(id, 0)
		if err != nil || v.Status != "failed" {
			t.Fatalf("recorded denial changed when the grant returned: %+v, %v", v, err)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("receiver saw %d forbidden requests", n)
	}
}

func TestEffectRecoveryAcrossDeploymentProfiles(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root, e := setup(t)
	var calls atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	target := effect.Target{URL: receiver.URL + "/notify", Strategy: "verify"}
	writeReviewGrant(t, root, target.URL, "")
	r := createEffectRun(t, e, effectWorkflow)
	task := r.tasks[0]
	i := effectIntent(r.ID, task.ID, r.plan.Steps[task.StepID], target, e.now())
	commitEffectPrefix(t, e, r, task.effectStart(&i))

	t.Setenv("TUKTUK_PROFILE", "airgapped")
	if _, err := Open(root); err == nil || !strings.Contains(err.Error(), "TUKTUK_PROFILE") {
		t.Fatalf("invalid profile did not refuse startup: %v", err)
	}
	for _, profile := range []string{"air-gapped", "restricted"} {
		t.Setenv("TUKTUK_PROFILE", profile)
		e, err := Open(root)
		if err != nil {
			t.Fatal(err)
		}
		v, _, err := e.Snapshot(r.ID, 0)
		if err != nil || v.Status != "pending" || v.Task.Phase != "reconcile" ||
			v.Task.Effect == nil || *v.Task.Effect != i || v.Task.IntentSeq != task.intentSeq || len(v.Events) != r.history.Len()+1 {
			t.Fatalf("recovery under %s did not preserve unmatched intent: %+v, %v", profile, v, err)
		}
	}
	t.Setenv("TUKTUK_PROFILE", "air-gapped")
	e, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.Resolve(policy.Operator, r.ID, ResolveRequest{task.ID, task.intentSeq, "applied", "resolve"})
	if err != nil || v.Status != "completed" || v.Task.Effect != nil {
		t.Fatalf("operator could not reconcile without I/O: %+v, %v", v.Task, err)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("receiver saw %d forbidden requests", n)
	}
}

func TestRecoveryRechecksGrantAfterVerification(t *testing.T) {
	root, e := setup(t)
	var checks, posts atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			checks.Add(1)
			if err := root.Remove("effects.json"); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		posts.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	target := effect.Target{URL: receiver.URL + "/notify", Strategy: "verify"}
	writeReviewGrant(t, root, target.URL, "")
	r := createEffectRun(t, e, effectWorkflow)
	task := r.tasks[0]
	intent := effectIntent(r.ID, task.ID, r.plan.Steps[task.StepID], target, e.now())
	commitEffectPrefix(t, e, r, task.effectStart(&intent))
	for range 2 {
		restarted, err := Open(root)
		if err != nil {
			t.Fatal(err)
		}
		view, _, err := restarted.Snapshot(r.ID, 0)
		if err != nil || view.Task.Phase != "reconcile" || view.Task.IntentSeq != task.intentSeq ||
			checks.Load() != 1 || posts.Load() != 0 {
			t.Fatalf("revocation during verification: task=%+v, GET=%d POST=%d err=%v", view.Task, checks.Load(), posts.Load(), err)
		}
	}
}
