package builtin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
)

func workerPluginPage(t *testing.T, plugin Plugin, host Host, req Request) Page {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	page, err := plugin.Open(ctx, host, req)
	if err != nil {
		t.Fatalf("%s/%s: %v", plugin.ID, req.Op, err)
	}
	return page
}

func workerPluginAction(t *testing.T, page Page, op string) Request {
	t.Helper()
	for _, action := range page.Actions {
		if action.Op == op {
			return Request{Op: op, Key: action.Key}
		}
	}
	t.Fatalf("action %q not available: %s", op, page.Text)
	return Request{}
}

func workerAwaitPhase(t *testing.T, e *engine.Engine, id, taskID, phase string) engine.View {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for {
		v, changed, err := e.Page(id, 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		if task, ok := omtTask(v, taskID); ok && task.Phase == phase {
			return v
		}
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatalf("task %s did not reach %s: %+v", taskID, phase, v.Tasks)
		}
	}
}

func reopenWorkerEngine(t *testing.T, host Host) Host {
	t.Helper()
	host.Engine.Stop()
	host.Engine.Wait()
	e, err := engine.Open(host.Root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Stop(); e.Wait() })
	return Host{Root: host.Root, Engine: e}
}

func TestOMTVibeSteersAndStopsOnlySelectedWorker(t *testing.T) {
	host, root := agentsTestEngine(t)
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
		case "/v1/responses":
			n := sends.Add(1)
			reply := fmt.Sprintf(`{"final":"draft %d"}`, n)
			fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, reply)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	models := fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":%q,"models":["demo"]}}}`, server.URL+"/v1")
	if err := home.Atomic(root, "models.json", []byte(models)); err != nil {
		t.Fatal(err)
	}
	const config = `{"batches":[[{"id":"design","account":"lab","model":"demo","task":"Propose an approach."},{"id":"verify","account":"lab","model":"demo","task":"Identify checks."}],[{"id":"summarize","account":"lab","model":"demo","task":"Prepare a summary."},{"id":"review","account":"lab","model":"demo","task":"Identify risks."}]],"attempts":8,"outputTokens":32768,"seconds":180}`
	if err := home.Atomic(root, vibeConfig, []byte(config)); err != nil {
		t.Fatal(err)
	}
	p := workerPluginPage(t, vibePlugin, host, Request{Op: "review-launch", Input: "Read only."})
	launch := workerPluginAction(t, p, "launch")
	if sends.Load() != 0 || len(host.Engine.List()) != 0 {
		t.Fatal("preview dispatched work")
	}
	p = workerPluginPage(t, vibePlugin, host, launch)
	id := workerPluginAction(t, p, "run").Key
	v := workerAwaitPhase(t, host.Engine, id, "c-worker-design", "model")
	if len(v.Tasks) != 3 || sends.Load() != 0 {
		t.Fatalf("start did not park only the first batch: %+v", v.Tasks)
	}
	if p = workerPluginPage(t, vibePlugin, host, launch); workerPluginAction(t, p, "run").Key != id || len(host.Engine.List()) != 1 {
		t.Fatal("duplicate confirmation spawned another delegation")
	}
	worker := Request{Op: "worker", Key: id + "/c-worker-design"}
	p = workerPluginPage(t, vibePlugin, host, worker)
	p = workerPluginPage(t, vibePlugin, host, workerPluginAction(t, p, "destination"))
	if sends.Load() != 0 || !strings.Contains(p.Text, "Propose an approach.") {
		t.Fatal("destination review did not keep the prompt private before authorization")
	}
	authorize := workerPluginAction(t, p, "authorize")
	workerPluginPage(t, vibePlugin, host, authorize)
	workerAwaitPhase(t, host.Engine, id, "c-worker-design", "answer")
	p = workerPluginPage(t, vibePlugin, host, worker)
	staleAccept := workerPluginAction(t, p, "accept")
	revise := workerPluginAction(t, p, "revise")
	revise.Input = "Make it concrete."
	p = workerPluginPage(t, vibePlugin, host, revise)
	if _, err := vibePlugin.Open(t.Context(), host, staleAccept); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("stale draft decision was not rejected: %v", err)
	}
	p = workerPluginPage(t, vibePlugin, host, workerPluginAction(t, p, "destination"))
	if !strings.Contains(p.Text, revise.Input) || sends.Load() != 1 {
		t.Fatal("steering did not wait for a newly reviewed model turn")
	}
	workerPluginPage(t, vibePlugin, host, workerPluginAction(t, p, "authorize"))
	workerAwaitPhase(t, host.Engine, id, "c-worker-design", "answer")
	p = workerPluginPage(t, vibePlugin, host, worker)
	workerPluginPage(t, vibePlugin, host, workerPluginAction(t, p, "accept"))
	p = workerPluginPage(t, vibePlugin, host, Request{Op: "worker", Key: id + "/c-worker-verify"})
	workerPluginPage(t, vibePlugin, host, workerPluginAction(t, p, "cancel"))
	workerAwaitPhase(t, host.Engine, id, "c-worker-review", "model")
	host = reopenWorkerEngine(t, host)
	p = workerPluginPage(t, vibePlugin, host, worker)
	if !strings.Contains(p.Text, "Accepted result\ndraft 2") || sends.Load() != 2 {
		t.Fatalf("accepted answer lost or unexpected retry: %q (sends %d)", p.Text, sends.Load())
	}
	v = workerAwaitPhase(t, host.Engine, id, "c-worker-verify", "done")
	if task, _ := omtTask(v, "c-worker-verify"); task.State != "cancelled" {
		t.Fatal("stopped worker did not remain cancelled")
	}
	if task, ok := omtTask(v, "c-worker-review"); !ok || task.Phase != "model" {
		t.Fatal("next batch did not remain parked after restart")
	}
}

func TestOMTResearchRetainsMeasuredVariantsAndExactResults(t *testing.T) {
	host, root := agentsTestEngine(t)
	const config = `{"variants":[{"id":"trim","steps":["trim"]},{"id":"trim-done","steps":["collapse-space","lower"]}],"cases":[{"input":"  HeLLO\u00a0  WORLD  ","expected":"hello world"},{"input":"\t","expected":""}],"iterations":4}`
	if err := home.Atomic(root, researchConfig, []byte(config)); err != nil {
		t.Fatal(err)
	}
	p := workerPluginPage(t, researchPlugin, host, Request{Op: "review-launch"})
	stale := workerPluginAction(t, p, "launch")
	if err := home.Atomic(root, researchConfig, []byte(strings.Replace(config, `"iterations":4`, `"iterations":5`, 1))); err != nil {
		t.Fatal(err)
	}
	if _, err := researchPlugin.Open(t.Context(), host, stale); err == nil || len(host.Engine.List()) != 0 {
		t.Fatal("a changed experiment was run against a stale review")
	}
	p = workerPluginPage(t, researchPlugin, host, Request{Op: "review-launch"})
	launch := workerPluginAction(t, p, "launch")
	p = workerPluginPage(t, researchPlugin, host, launch)
	id := workerPluginAction(t, p, "run").Key
	if !strings.Contains(p.Text, "trim-done · 2/2 matched") || !strings.Contains(p.Text, "trim · 1/2 matched") || !strings.Contains(p.Text, "Best fully scored variant: trim-done") {
		t.Fatalf("incorrect exact-match comparison: %s", p.Text)
	}
	trial := workerPluginPage(t, researchPlugin, host, Request{Op: "trial", Key: id + "/trim"})
	if !strings.Contains(trial.Text, "Actual: \"HeLLO") || !strings.Contains(trial.Text, "Actual: \"\"") {
		t.Fatalf("journal did not retain actual trial output: %s", trial.Text)
	}
	if err := root.Remove(researchConfig); err != nil {
		t.Fatal(err)
	}
	host = reopenWorkerEngine(t, host)
	if replay := workerPluginPage(t, researchPlugin, host, launch); replay.Text != p.Text || len(host.Engine.List()) != 1 {
		t.Fatal("duplicate request after restart remeasured or lost the stored experiment")
	}
	log := workerPluginPage(t, researchPlugin, host, Request{Op: "journal", Key: id + "/0"})
	if !strings.Contains(log.Text, "parallel.spawn") || !strings.Contains(log.Text, "case-trim-1-fail") {
		t.Fatalf("engine did not record the actual trial branches: %s", log.Text)
	}
	if _, err := vibePlugin.Open(t.Context(), host, Request{Op: "run", Key: id}); !errors.Is(err, engine.ErrMissing) {
		t.Fatalf("vibe accepted an unrelated experiment run: %v", err)
	}
}
