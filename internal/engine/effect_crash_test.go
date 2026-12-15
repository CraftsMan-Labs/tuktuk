package engine_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
)

const sendStep = `{"id":"send","type":"effect","action":"notify","body":{ "z":9007199254740993, "case":"A" },"next":"done"}`
const sendPlan = `{"version":1,"id":"send","start":"send","steps":[` + sendStep + `,{"id":"done","type":"end"}]}`

func configureEffect(t *testing.T, root *os.Root, url, strategy string) {
	t.Helper()
	ttl := ""
	if strategy == "idempotent" {
		ttl = `,"ttlSeconds":300`
	}
	cfg := fmt.Sprintf(`{"notify":{"url":%q,"strategy":%q%s}}`, url+"/notify", strategy, ttl)
	if err := home.Atomic(root, "effects.json", []byte(cfg)); err != nil {
		t.Fatal(err)
	}
}

func submitEffect(t *testing.T, root *os.Root, e *engine.Engine, doc string) engine.View {
	t.Helper()
	if err := home.Atomic(root, "workflows/send.json", []byte(doc)); err != nil {
		t.Fatal(err)
	}
	v, err := e.Start(actor, engine.Start{PlanID: "send", CommandID: "submit", Input: []byte(`{"private":"not-for-dispatch"}`)})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// The receiver lives outside the worker process. Kill the worker while the
// first POST is held open, so it cannot have persisted a response.
func TestEffectCrashBoundary(t *testing.T) {
	if path := os.Getenv("TUKTUK_TEST_CRASH_ROOT"); path != "" {
		root, err := home.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		submitEffect(t, root, reopen(t, root), sendPlan)
		t.Fatal("worker returned before interruption")
	}
	for _, tc := range []struct{ strategy, mode, methods, status string }{
		{"idempotent", "accepted", "POST POST", "completed"},
		{"verify", "accepted", "POST GET", "completed"},
		{"verify", "absent", "POST GET POST", "completed"},
		{"verify", "unknown", "POST GET", "pending"},
		{"manual", "accepted", "POST", "pending"},
		{"idempotent", "revoked", "POST", "pending"},
	} {
		t.Run(tc.strategy+"/"+tc.mode, func(t *testing.T) {
			root := fresh(t)
			received := make(chan struct{})
			release := make(chan struct{})
			var mu sync.Mutex
			var methods []string
			var key string
			writes := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				mu.Lock()
				first := len(methods) == 0
				methods = append(methods, r.Method)
				if first {
					key = r.Header.Get("X-TukTuk-Effect")
				}
				if key == "" || r.Header.Get("X-TukTuk-Effect") != key || r.URL.Path != "/notify" {
					t.Error("effect identity changed")
				}
				code := http.StatusNoContent
				if r.Method == "POST" {
					if err != nil || string(body) != `{"case":"A","z":9007199254740993}` {
						t.Error("unexpected dispatch body", string(body), err)
					}
					if tc.strategy == "idempotent" && r.Header.Get("Idempotency-Key") != key {
						t.Error("missing stable dedup key")
					}
					if !(first && tc.mode == "absent") && (writes == 0 || tc.strategy != "idempotent") {
						writes++
					}
				} else if tc.mode == "unknown" {
					code = 503
				} else if writes == 0 {
					code = 404
				}
				mu.Unlock()
				if first {
					close(received)
					<-release
				}
				w.WriteHeader(code)
			}))
			defer srv.Close()
			defer close(release)
			configureEffect(t, root, srv.URL, tc.strategy)
			cmd := exec.Command(os.Args[0], "-test.run=^TestEffectCrashBoundary$")
			cmd.Env = append(os.Environ(), "TUKTUK_TEST_CRASH_ROOT="+root.Name())
			var output bytes.Buffer
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case <-received:
				if err := cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				if <-done == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
					t.Fatal(cmd.ProcessState, output.String())
				}
			case err := <-done:
				t.Fatal(err, output.String())
			case <-time.After(5 * time.Second):
				cmd.Process.Kill()
				<-done
				t.Fatal("no dispatch", output.String())
			}
			if tc.mode == "revoked" {
				if err := root.Remove("effects.json"); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				e := reopen(t, root)
				runs := e.List()
				if len(runs) != 1 || runs[0].Status != tc.status {
					t.Fatal(runs)
				}
				v := snapshot(t, e, runs[0].ID)
				if tc.status == "pending" && (v.Task.Phase != "reconcile" || v.Task.IntentSeq != 2) {
					t.Fatal(v.Task)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if strings.Join(methods, " ") != tc.methods || writes != 1 {
				t.Fatalf("requests %v; writes %d", methods, writes)
			}
		})
	}
}

func TestEffectResolutionRace(t *testing.T) {
	var calls int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		http.Error(w, "unknown", 503)
	}))
	defer srv.Close()
	root := fresh(t)
	configureEffect(t, root, srv.URL, "idempotent")
	v := submitEffect(t, root, reopen(t, root), sendPlan)
	e := reopen(t, root)
	if v.Task.Phase != "reconcile" {
		t.Fatal(v.Task)
	}
	results := make(chan error, 2)
	for _, choice := range []string{"applied", "notApplied"} {
		go func() {
			_, err := e.Resolve(actor, v.ID, engine.ResolveRequest{TaskID: v.ID, IntentSeq: v.Task.IntentSeq, CommandID: choice, Resolution: choice})
			results <- err
		}()
	}
	a, b := <-results, <-results
	if !(a == nil && errors.Is(b, engine.ErrConflict) || b == nil && errors.Is(a, engine.ErrConflict)) {
		t.Fatal(a, b)
	}
	got := snapshot(t, reopen(t, root), v.ID)
	if got.Status != "completed" && got.Status != "failed" {
		t.Fatal(got.Task)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("resolution caused %d POSTs", calls)
	}
}

func TestEffectCancellationRetainsEvidence(t *testing.T) {
	const fork = `{"version":1,"id":"send","start":"split","steps":[
	{"id":"split","type":"parallel","children":["send","review"],"join":"failFast","next":"final"},
	{"id":"review","type":"approval","prompt":"OK?","onApprove":"ok"},
	{"id":"ok","type":"end"},{"id":"final","type":"end"},` + sendStep + `,{"id":"done","type":"end"}]}`
	for _, outcome := range []string{"cancelled", "rejected"} {
		t.Run(outcome, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
			defer srv.Close()
			root := fresh(t)
			configureEffect(t, root, srv.URL, "manual")
			e := reopen(t, root)
			v := submitEffect(t, root, e, fork)
			seq := task(t, v, "c-send").IntentSeq
			var err error
			if outcome == "cancelled" {
				_, err = e.Cancel(actor, v.ID, engine.CancelRequest{TaskID: v.ID, CommandID: "stop"})
			} else {
				_, err = e.Decide(actor, v.ID, decision(t, v, "c-review", "reject"))
			}
			if err != nil {
				t.Fatal(err)
			}
			e = reopen(t, root)
			parked := snapshot(t, e, v.ID)
			child := task(t, parked, "c-send")
			if parked.Status != "pending" || child.Phase != "reconcile" || child.Effect == nil || child.IntentSeq != seq {
				t.Fatal(parked.Tasks)
			}
			got, err := e.Resolve(actor, v.ID, engine.ResolveRequest{TaskID: child.ID, IntentSeq: seq, Resolution: "applied", CommandID: "confirmed"})
			if err != nil || got.Status != outcome || task(t, got, child.ID).State != "cancelled" {
				t.Fatal(got.Tasks, err)
			}
			if snapshot(t, reopen(t, root), v.ID).Status != outcome {
				t.Fatal("cleanup was not durable")
			}
		})
	}
}

// A receiver may call back synchronously before returning its HTTP response.
func TestEffectEarlySignal(t *testing.T) {
	root := fresh(t)
	var e *engine.Engine
	var calls atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		id := e.List()[0].ID
		v, _, err := e.Snapshot(id, 0)
		if err != nil || v.Task.Phase != "effect" || v.Task.IntentSeq != len(v.Events) {
			t.Errorf("missing committed intent before POST: %+v, %v", v.Task, err)
			w.WriteHeader(500)
			return
		}
		result, _, err := e.Signal(actor, id, engine.SignalRequest{
			TaskID: id, CommandID: "callback", Signal: "received", Key: "order",
			Version: 1, Value: []byte(`{"receipt":"private-callback"}`),
		})
		if err != nil || result != "delivered" {
			t.Errorf("early receipt: %s, %v", result, err)
		}
		w.WriteHeader(http.StatusCreated)
	}))
	configureEffect(t, root, "http://"+srv.Listener.Addr().String(), "manual")
	e = reopen(t, root)
	srv.Start()
	defer srv.Close()
	doc := strings.Replace(sendPlan, `{"id":"done","type":"end"}`,
		`{"id":"done","type":"signal","signal":"received","key":"order","onSignal":"end"},{"id":"end","type":"end"}`, 1)
	v := submitEffect(t, root, e, doc)
	if v.Status != "completed" {
		t.Fatal(v.Task)
	}
	retry := submitEffect(t, root, reopen(t, root), doc)
	if retry.ID != v.ID || retry.Status != "completed" || calls.Load() != 1 {
		t.Fatalf("start retry dispatched again: %s, %d calls", retry.ID, calls.Load())
	}
	for _, event := range retry.Events {
		if bytes.Contains(event.Payload, []byte("private-callback")) {
			t.Fatal("receipt exposed after recovery")
		}
	}
}
