package engine

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tuktuk/internal/effect"
	"tuktuk/internal/home"
	"tuktuk/internal/policy"
	"tuktuk/internal/store"
)

const reviewGate = `{"version":"v1","allowEdit":true,"hooks":[{"type":"set","field":"queue","value":"support"},{"type":"denyIf","field":"blocked","equals":true},{"type":"review"}]}`

func writeReviewGrant(t *testing.T, root *os.Root, url, gate string) {
	t.Helper()
	if gate != "" {
		gate = `,"gate":` + gate
	}
	cfg := fmt.Sprintf(`{"notify":{"url":%q,"strategy":"verify"%s}}`, url, gate)
	if err := home.Atomic(root, "effects.json", []byte(cfg)); err != nil {
		t.Fatal(err)
	}
}

func startReviewWorkflow(t *testing.T, e *Engine, workflow string) View {
	t.Helper()
	if err := home.Atomic(e.root, "workflows/effects.json", []byte(workflow)); err != nil {
		t.Fatal(err)
	}
	v, err := e.Start(policy.Operator, Start{"effects", []byte(`{}`), "review-run"})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func boundReview(t *testing.T, task Task, decision, commandID string) ReviewRequest {
	t.Helper()
	if task.Review == nil {
		t.Fatalf("task %s did not request review: %+v", task.ID, task.Checkpoint)
	}
	a := task.Review
	return ReviewRequest{TaskID: task.ID, StepID: a.StepID, ApprovalSeq: a.ApprovalSeq,
		Digest: a.Digest, PolicyDigest: a.PolicyDigest, Decision: decision, CommandID: commandID}
}

func TestReviewSequentialEffectsAndDetachedViews(t *testing.T) {
	root, e := setup(t)
	sent := make(chan string, 4)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read receiver: %v", err)
		}
		sent <- string(body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	// Open had no grants; the new gate must still apply to a fresh intent.
	writeReviewGrant(t, root, receiver.URL+"/notify", reviewGate)
	const workflow = `{"version":1,"id":"effects","start":"send","steps":[
	{"id":"send","type":"effect","action":"notify","body":{"case":42},"next":"also"},
	{"id":"also","type":"effect","action":"notify","body":{"case":9007199254740993},"next":"done"},
	{"id":"done","type":"end"}]}`
	initial := startReviewWorkflow(t, e, workflow)
	edit := boundReview(t, initial.Task, "edit", "change")
	if initial.Status != "pending" || initial.Approval != nil || initial.Task.Review.Body != `{"case":42,"queue":"support"}` {
		t.Fatalf("gated task did not wait on transformed bytes: %+v", initial.Task)
	}
	// Neither modifying a returned review nor rewriting its event can affect a
	// later snapshot, an authorization check or the journal hash chain.
	initial.Task.Review.Body = `{"forged":true}`
	initial.Events[1].Payload[0] = '!'
	initial.Events[1].Seq = -1
	if _, err := e.Decide(policy.Operator, initial.ID, Decision{initial.ID, "send", edit.ApprovalSeq, "approve", "ordinary"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("ordinary approval authorized a review: %v", err)
	}
	edit.Body = []byte(`{"blocked":true}`)
	if _, err := e.Review(policy.Operator, initial.ID, edit); !errors.Is(err, policy.ErrDenied) {
		t.Fatalf("denyIf did not deny replacement: %v", err)
	}
	edit.Body = []byte(`{"large":9007199254740995,"queue":"not-support"}`)
	edited, err := e.Review(policy.Operator, initial.ID, edit)
	const wantFirst = `{"large":9007199254740995,"queue":"support"}`
	if err != nil || edited.Task.Review == nil || edited.Task.Review.Body != wantFirst ||
		edited.Events[1].Seq != edit.ApprovalSeq || !bytes.Contains(edited.Events[1].Payload, []byte(`"review.requested"`)) {
		t.Fatalf("edit or detached history: %+v, %v", edited, err)
	}
	stale := edit
	stale.Decision, stale.CommandID, stale.Body = "approve", "old-binding", nil
	if _, err := e.Review(policy.Operator, initial.ID, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("approved superseded bytes: %v", err)
	}
	if len(sent) != 0 {
		t.Fatalf("sent unapproved bytes: %q", <-sent)
	}
	second, err := e.Review(policy.Operator, initial.ID, boundReview(t, edited.Task, "approve", "first"))
	const wantSecond = `{"case":9007199254740993,"queue":"support"}`
	if err != nil || second.Task.Review == nil || second.Task.Review.StepID != "also" || second.Task.Review.Body != wantSecond || len(sent) != 1 {
		t.Fatalf("successor reused first review or first bytes changed: %+v, %v, posts=%d", second.Task, err, len(sent))
	}
	if body := <-sent; body != wantFirst {
		t.Fatalf("first approved bytes: %s", body)
	}
	e, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.Review(policy.Operator, initial.ID, boundReview(t, second.Task, "approve", "second"))
	if err != nil || v.Status != "completed" || len(sent) != 1 {
		t.Fatalf("second approval: %+v, %v, posts=%d", v.Task, err, len(sent))
	}
	if body := <-sent; body != wantSecond {
		t.Fatalf("second approved bytes: %s", body)
	}
}

func TestReviewPolicyDriftResetsReplacementWhenEditRevoked(t *testing.T) {
	root, e := setup(t)
	var sent atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sent.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	writeReviewGrant(t, root, receiver.URL+"/notify", reviewGate)
	v := startReviewWorkflow(t, e, effectWorkflow)
	edit := boundReview(t, v.Task, "edit", "change")
	edit.Body = []byte(`{"case":99}`)
	v, err := e.Review(policy.Operator, v.ID, edit)
	if err != nil {
		t.Fatal(err)
	}
	// The caller owns the request bytes, even after the engine accepts them.
	copy(edit.Body, `{"case":11}`)
	stale := boundReview(t, v.Task, "approve", "stale")
	changedGate := strings.Replace(reviewGate, `"support"`, `"escalation"`, 1)
	writeReviewGrant(t, root, receiver.URL+"/notify", changedGate)
	refreshed, err := e.Review(policy.Operator, v.ID, stale)
	if !errors.Is(err, ErrConflict) || refreshed.Task.Review == nil || refreshed.Task.Review.ApprovalSeq == stale.ApprovalSeq ||
		refreshed.Task.Review.PolicyDigest == stale.PolicyDigest || refreshed.Task.Review.Body != `{"case":99,"queue":"escalation"}` {
		t.Fatalf("changed hook did not transform original replacement: %+v, %v", refreshed.Task, err)
	}
	stale = boundReview(t, refreshed.Task, "approve", "revoke-edit")
	writeReviewGrant(t, root, receiver.URL+"/notify", strings.Replace(changedGate, `"allowEdit":true`, `"allowEdit":false`, 1))
	refreshed, err = e.Review(policy.Operator, v.ID, stale)
	if !errors.Is(err, ErrConflict) || refreshed.Task.Review == nil || refreshed.Task.Review.ApprovalSeq == stale.ApprovalSeq ||
		refreshed.Task.Review.AllowEdit || refreshed.Task.Review.Body != `{"case":42,"queue":"escalation"}` || sent.Load() != 0 {
		t.Fatalf("stale edited proposal not invalidated: %+v, %v, posts=%d", refreshed.Task, err, sent.Load())
	}
	edit = boundReview(t, refreshed.Task, "edit", "disabled-edit")
	edit.Body = []byte(`{"case":100}`)
	if _, err := e.Review(policy.Operator, v.ID, edit); !errors.Is(err, policy.ErrDenied) {
		t.Fatalf("editing disabled proposal: %v", err)
	}
	v, err = e.Review(policy.Operator, v.ID, boundReview(t, refreshed.Task, "reject", "reject"))
	if err != nil || v.Status != "rejected" || v.Task.Review != nil || sent.Load() != 0 {
		t.Fatalf("reject dispatched or left a live binding: %+v, %v, posts=%d", v.Task, err, sent.Load())
	}
}

func TestReviewReplayRejectsForgedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prefix int
	}{
		{"requested-body", 0}, {"edited-body", 1}, {"old-decision", 2},
		{"unreviewed-intent", 3}, {"intent-old-sequence", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, e := setup(t)
			r := createEffectRun(t, e, effectWorkflow)
			task := r.tasks[0]
			s := r.plan.Steps[task.StepID]
			target := effect.Target{URL: "http://127.0.0.1:1/notify", Strategy: "verify"}
			gate := effect.Gate{Version: "v1", AllowEdit: true, Hooks: []effect.Hook{
				{Type: "set", Field: "queue", Value: []byte(`"support"`)}, {Type: "review"},
			}}
			requested, _ := r.reviewCheckpoint(task, s, target, gate)
			forged := requested
			if tc.prefix >= 1 {
				commitEffectPrefix(t, e, r, forged)
				var err error
				forged, err = r.reviewCommand(task, s, policy.Operator, "edit", "edit", []byte(`{"case":99}`))
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.prefix >= 2 {
				commitEffectPrefix(t, e, r, forged)
				var err error
				forged, err = r.reviewCommand(task, s, policy.Operator, "approve", "approve", nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.prefix >= 3 {
				commitEffectPrefix(t, e, r, forged)
				if tc.name != "unreviewed-intent" {
					s = task.approvedStep(s)
				}
				i := effectIntent(r.ID, task.ID, s, target, e.now())
				forged = task.effectStart(&i)
			}
			switch tc.name {
			case "requested-body":
				forged.Review.Body = `{"case":42}`
			case "edited-body":
				forged.Review.Body = `{"case":99,"queue":"forged"}`
			case "old-decision":
				forged.Review = requested.Review
			case "intent-old-sequence":
				forged.ApprovalSeq = requested.Review.ApprovalSeq
			}
			if _, err := store.Append(root, r.ID, snapshotEvents(t, e, r.ID), "task.transition", forged); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(root); !errors.Is(err, ErrConflict) {
				t.Fatalf("replayed forged review evidence: %v", err)
			}
		})
	}
}

func TestReviewRechecksGrantBeforeFreshDispatch(t *testing.T) {
	root, e := setup(t)
	var calls atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	writeReviewGrant(t, root, receiver.URL+"/notify", reviewGate)
	v := startReviewWorkflow(t, e, effectWorkflow)
	now := e.now
	e.now = func() time.Time {
		// Intent construction occurs after the pre-intent authorization read.
		writeReviewGrant(t, root, receiver.URL+"/notify", strings.Replace(reviewGate, `"support"`, `"other"`, 1))
		return now()
	}
	v, err := e.Review(policy.Operator, v.ID, boundReview(t, v.Task, "approve", "approve"))
	if err != nil || v.Task.Phase != "reconcile" || v.Task.IntentSeq == 0 || calls.Load() != 0 {
		t.Fatalf("dispatch used a superseded authorization: %+v, %v, calls=%d", v.Task, err, calls.Load())
	}
}

func TestReviewLegacyIntentWithNewGateRequiresReconciliation(t *testing.T) {
	root, e := setup(t)
	var calls atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer receiver.Close()
	r := createEffectRun(t, e, effectWorkflow)
	target := effect.Target{URL: receiver.URL + "/notify", Strategy: "verify"}
	task := r.tasks[0]
	i := effectIntent(r.ID, task.ID, r.plan.Steps[task.StepID], target, e.now())
	commitEffectPrefix(t, e, r, task.effectStart(&i))
	writeReviewGrant(t, root, target.URL, reviewGate)
	restarted, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	v, _, err := restarted.Snapshot(r.ID, 0)
	if err != nil || v.Status != "pending" || v.Task.Phase != "reconcile" || v.Task.IntentSeq != 2 ||
		v.Task.Review != nil || calls.Load() != 0 {
		t.Fatalf("new gate allowed recovery I/O for an ungated intent: %+v, %v, calls=%d", v.Task, err, calls.Load())
	}
}

func TestReviewChildCancellationInvalidatesBinding(t *testing.T) {
	root, e := setup(t)
	writeReviewGrant(t, root, "http://127.0.0.1:1/notify", reviewGate)
	v := startReviewWorkflow(t, e, parallelEffects)
	approve := boundReview(t, v.Tasks[1], "approve", "after-stop")
	v, err := e.Cancel(policy.Operator, v.ID, CancelRequest{TaskID: v.ID, CommandID: "stop"})
	if err != nil || v.Status != "cancelled" || v.Tasks[1].Review != nil || v.Tasks[1].Effect != nil {
		t.Fatalf("cancellation discarded waiting state incorrectly: %+v, %v", v, err)
	}
	e, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Review(policy.Operator, v.ID, approve); !errors.Is(err, ErrConflict) {
		t.Fatalf("cancelled child approved after reopen: %v", err)
	}
}
