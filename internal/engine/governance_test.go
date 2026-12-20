package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/effect"
	"tuktuk/internal/home"
	"tuktuk/internal/policy"
)

func TestGovernanceRechecksReviewedBodyAndRecovery(t *testing.T) {
	root, e := setup(t)
	const denied = `{"governance":{"rules":{"case":"^classified$"}}}`
	var posts, checks atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			checks.Add(1)
			if err := home.Atomic(root, "models.json", []byte(denied)); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		posts.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	url := receiver.URL + "/notify"
	writeReviewGrant(t, root, url, reviewGate)
	workflow := strings.Replace(effectWorkflow, `"case":42`, `"case":"class\u0069fied"`, 1)
	pending := startReviewWorkflow(t, e, workflow)
	if err := home.Atomic(root, "models.json", []byte(denied)); err != nil {
		t.Fatal(err)
	}
	v, err := e.Review(policy.Operator, pending.ID, boundReview(t, pending.Task, "approve", "approve"))
	if err != nil || v.Status != "failed" || v.Task.IntentSeq != 0 || posts.Load() != 0 {
		t.Fatal("review widened destination policy", v.Task, err)
	}
	allow := fmt.Sprintf(`{"governance":{"rules":{"case":"^classified$"},"effects":{"notify":{%q:{"case":"allow"}}}}}`, url)
	if err := home.Atomic(root, "models.json", []byte(allow)); err != nil {
		t.Fatal(err)
	}
	writeReviewGrant(t, root, url, "")
	r := createEffectRun(t, e, workflow)
	task := r.tasks[0]
	i := effectIntent(r.ID, task.ID, r.plan.Steps[task.StepID], effect.Target{URL: url, Strategy: "verify"}, e.now())
	commitEffectPrefix(t, e, r, task.effectStart(&i))
	restarted, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	v, _, err = restarted.Snapshot(r.ID, 0)
	if err != nil || v.Task.Phase != "reconcile" || checks.Load() != 1 || posts.Load() != 0 {
		t.Fatalf("recovery resent after policy changed: %+v, GET=%d POST=%d err=%v", v.Task, checks.Load(), posts.Load(), err)
	}
}
