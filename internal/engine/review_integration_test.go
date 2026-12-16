package engine_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/policy"
)

const supportGate = `{"version":"v1","allowEdit":true,"hooks":[{"type":"set","field":"queue","value":"support"},{"type":"denyIf","field":"blocked","equals":true},{"type":"review"}]}`

func grantReview(t *testing.T, root *os.Root, url, gate string) {
	t.Helper()
	config := fmt.Sprintf(`{"notify":{"url":%q,"strategy":"idempotent","ttlSeconds":300,"gate":%s}}`, url+"/notify", gate)
	if err := home.Atomic(root, "effects.json", []byte(config)); err != nil {
		t.Fatal(err)
	}
}

func reviewReceiver(t *testing.T) (string, func(...string)) {
	t.Helper()
	var mu sync.Mutex
	var bodies []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil || r.Method != "POST" || r.URL.Path != "/notify" {
			t.Errorf("unexpected request %s %s: %v", r.Method, r.URL.Path, err)
		}
		mu.Lock()
		bodies = append(bodies, string(data))
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(s.Close)
	return s.URL, func(want ...string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(bodies) != len(want) || strings.Join(bodies, "\n") != strings.Join(want, "\n") {
			t.Fatalf("receiver got %q, want %q", bodies, want)
		}
	}
}

func reviewCommand(t *testing.T, task engine.Task, choice string) engine.ReviewRequest {
	t.Helper()
	r := task.Review
	if r == nil || task.Phase != "review" || task.Approval != nil || r.ApprovalSeq <= 1 || r.Digest == "" || r.PolicyDigest == "" {
		t.Fatalf("missing independent review: %+v", task)
	}
	return engine.ReviewRequest{TaskID: task.ID, StepID: r.StepID, ApprovalSeq: r.ApprovalSeq, Digest: r.Digest, PolicyDigest: r.PolicyDigest, Decision: choice, CommandID: fmt.Sprintf("%s-%d", choice, r.ApprovalSeq)}
}

func TestReviewEditRequiresNewDecision(t *testing.T) {
	url, sent := reviewReceiver(t)
	root := fresh(t)
	e := reopen(t, root)
	// Installing a mandatory gate after startup must not leave a cached bypass.
	grantReview(t, root, url, supportGate)
	v := submitEffect(t, root, e, sendPlan)
	approve := reviewCommand(t, v.Task, "approve")
	if v.Status != "pending" || v.Task.Review.Body != `{"case":"A","queue":"support","z":9007199254740993}` {
		t.Fatal(v.Task.Review)
	}
	if _, err := e.Review("unknown", v.ID, approve); !errors.Is(err, policy.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := e.Decide(actor, v.ID, engine.Decision{RunID: v.ID, StepID: "send", ApprovalSeq: approve.ApprovalSeq, Decision: "approve", CommandID: "generic"}); !errors.Is(err, engine.ErrConflict) {
		t.Fatal(err)
	}
	edit := reviewCommand(t, v.Task, "edit")
	edit.Body = []byte(`{"blocked":true}`)
	if _, err := e.Review(actor, v.ID, edit); err == nil {
		t.Fatal("edit bypassed denyIf")
	}
	edit.Body = []byte(`{"queue":"escape","case":9007199254740995}`)
	v, err := e.Review(actor, v.ID, edit)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"case":9007199254740995,"queue":"support"}`
	current := reviewCommand(t, v.Task, "approve")
	if current.ApprovalSeq <= approve.ApprovalSeq || current.Digest == approve.Digest || v.Task.Review.Body != want {
		t.Fatal(v.Task.Review)
	}
	e = reopen(t, root)
	for _, stale := range []engine.ReviewRequest{approve, edit} {
		if _, err := e.Review(actor, v.ID, stale); !errors.Is(err, engine.ErrConflict) {
			t.Fatalf("stale %s: %v", stale.Decision, err)
		}
	}
	for _, change := range []func(*engine.ReviewRequest){
		func(c *engine.ReviewRequest) { c.Digest = approve.Digest },
		func(c *engine.ReviewRequest) { c.PolicyDigest = strings.Repeat("0", 64) },
		func(c *engine.ReviewRequest) { c.StepID = "done" },
		func(c *engine.ReviewRequest) { c.Body = []byte(`{}`) },
	} {
		bad := current
		change(&bad)
		if _, err := e.Review(actor, v.ID, bad); err == nil {
			t.Fatal("accepted mismatched review")
		}
	}
	sent()
	v, err = e.Review(actor, v.ID, current)
	if err != nil || v.Status != "completed" {
		t.Fatal(err, v.Task)
	}
	if _, err := reopen(t, root).Review(actor, v.ID, current); !errors.Is(err, engine.ErrConflict) {
		t.Fatal(err)
	}
	sent(want)
	// A crash after approval but before intent must send the edited bytes
	// exactly once in that history, not the plan's original body.
	approved := reviewPrefix(t, root, v.ID, "review.decided")
	grantReview(t, approved, url, supportGate)
	for range 2 {
		if got := snapshot(t, reopen(t, approved), v.ID); got.Status != "completed" {
			t.Fatal(got.Task)
		}
	}
	sent(want, want)

	// Revoking edit permission before dispatch must discard the replacement.
	restricted := reviewPrefix(t, root, v.ID, "review.decided")
	grantReview(t, restricted, url, strings.Replace(supportGate, `"allowEdit":true`, `"allowEdit":false`, 1))
	pending := snapshot(t, reopen(t, restricted), v.ID)
	if r := pending.Task.Review; r == nil || r.AllowEdit || r.Body != `{"case":"A","queue":"support","z":9007199254740993}` {
		t.Fatalf("revoked editor input survived reauthorization: %+v", r)
	}
	sent(want, want)
}

// Save the actual writer's synced prefixes to exercise both sides of the
// intent boundary. A missing acknowledgement must never become a new review.
func reviewPrefix(t *testing.T, src *os.Root, id, kind string) *os.Root {
	t.Helper()
	path := "runs/" + id + "/events.jsonl"
	data, err := src.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for line := range bytes.Lines(data) {
		n += len(line)
		if !bytes.Contains(line, []byte(`"kind":"`+kind+`"`)) {
			continue
		}
		root := fresh(t)
		if err := home.Dir(root, "runs/"+id); err != nil {
			t.Fatal(err)
		}
		if err := home.Atomic(root, path, data[:n]); err != nil {
			t.Fatal(err)
		}
		return root
	}
	t.Fatalf("missing %s", kind)
	return nil
}

func TestReviewCrashAcrossGrantChanges(t *testing.T) {
	url, sent := reviewReceiver(t)
	other, otherSent := reviewReceiver(t)
	src := fresh(t)
	grantReview(t, src, url, supportGate)
	e := reopen(t, src)
	v := submitEffect(t, src, e, sendPlan)
	old := reviewCommand(t, v.Task, "approve")
	body := v.Task.Review.Body
	if _, err := e.Review(actor, v.ID, old); err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(supportGate, "support", "billing", 1)
	for _, boundary := range []string{"review.requested", "review.decided", "effect.intent"} {
		for _, change := range []string{"gate removed", "grant removed", "same version edit", "destination"} {
			t.Run(boundary+"/"+change, func(t *testing.T) {
				root := reviewPrefix(t, src, v.ID, boundary)
				switch change {
				case "gate removed":
					configureEffect(t, root, url, "idempotent")
				case "same version edit":
					grantReview(t, root, url, changed)
				case "destination":
					grantReview(t, root, other, supportGate)
				}
				for range 2 {
					engine2 := reopen(t, root)
					got := snapshot(t, engine2, v.ID)
					switch {
					case boundary == "effect.intent":
						if got.Task.Phase != "reconcile" || got.Task.Effect == nil {
							t.Fatal(got.Task)
						}
					case strings.HasSuffix(change, "removed"):
						if got.Status != "failed" {
							t.Fatal(got.Task)
						}
					default:
						fresh := reviewCommand(t, got.Task, "approve")
						if fresh.ApprovalSeq <= old.ApprovalSeq || fresh.Digest == old.Digest {
							t.Fatal("reused old approval", got.Task.Review)
						}
						if change == "same version edit" && fresh.PolicyDigest == old.PolicyDigest {
							t.Fatal("policy contents ignored")
						}
					}
					if _, err := engine2.Review(actor, v.ID, old); err == nil {
						t.Fatal("stale decision accepted")
					}
				}
				sent(body)
				otherSent()
			})
		}
	}
}

func TestLiveGateChangeDoesNotConsumeOldApproval(t *testing.T) {
	url, sent := reviewReceiver(t)
	root := fresh(t)
	grantReview(t, root, url, supportGate)
	e := reopen(t, root)
	v := submitEffect(t, root, e, sendPlan)
	old := reviewCommand(t, v.Task, "approve")
	grantReview(t, root, url, strings.Replace(supportGate, `"allowEdit":true`, `"allowEdit":false`, 1))
	if _, err := e.Review(actor, v.ID, old); !errors.Is(err, engine.ErrConflict) {
		t.Fatal(err)
	}
	v = snapshot(t, e, v.ID)
	edit := reviewCommand(t, v.Task, "edit")
	edit.Body = []byte(`{"case":"override"}`)
	if _, err := e.Review(actor, v.ID, edit); !errors.Is(err, policy.ErrDenied) {
		t.Fatal(err)
	}
	sent()
	approval := reviewCommand(t, v.Task, "approve")
	if approval.ApprovalSeq == old.ApprovalSeq || approval.PolicyDigest == old.PolicyDigest || v.Task.Review.AllowEdit {
		t.Fatal(v.Task.Review)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := e.Review(actor, v.ID, approval); results <- err }()
	}
	a, b := <-results, <-results
	if !(a == nil && errors.Is(b, engine.ErrConflict) || b == nil && errors.Is(a, engine.ErrConflict)) {
		t.Fatal(a, b)
	}
	sent(v.Task.Review.Body)
}

func TestUnreviewedIntentCannotRecoverThroughNewGate(t *testing.T) {
	url, sent := reviewReceiver(t)
	src := fresh(t)
	configureEffect(t, src, url, "idempotent")
	v := submitEffect(t, src, reopen(t, src), sendPlan)
	root := reviewPrefix(t, src, v.ID, "effect.intent")
	grantReview(t, root, url, supportGate)
	got := snapshot(t, reopen(t, root), v.ID)
	if got.Task.Phase != "reconcile" || got.Task.Review != nil {
		t.Fatal(got.Task)
	}
	sent(`{"case":"A","z":9007199254740993}`)
}

func TestReviewDoesNotCrossParallelRuns(t *testing.T) {
	const doc = `{"version":1,"id":"send","start":"split","steps":[
	{"id":"split","type":"parallel","children":["send","other"],"join":"allSettled","next":"end"},
	{"id":"other","type":"end"},{"id":"end","type":"end"},` + sendStep + `,{"id":"done","type":"end"}]}`
	url, sent := reviewReceiver(t)
	root := fresh(t)
	grantReview(t, root, url, supportGate)
	e := reopen(t, root)
	first := submitEffect(t, root, e, doc)
	second, err := e.Start(actor, engine.Start{PlanID: "send", CommandID: "second", Input: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	req := reviewCommand(t, task(t, first, "c-send"), "approve")
	if _, err := e.Review(actor, second.ID, req); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("cross-run decision", err)
	}
	if _, err := e.Cancel(actor, first.ID, engine.CancelRequest{TaskID: first.ID, CommandID: "stop"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Review(actor, first.ID, req); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("cancelled child decision", err)
	}
	reject := reviewCommand(t, task(t, second, "c-send"), "reject")
	got, err := e.Review(actor, second.ID, reject)
	if err != nil || got.Status != "completed" || task(t, got, "c-send").State != "rejected" {
		t.Fatal(got.Tasks, err)
	}
	sent()
}
