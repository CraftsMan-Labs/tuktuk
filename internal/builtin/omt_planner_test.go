package builtin

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
	"tuktuk/internal/policy"
)

func omtPlanTestHost(t *testing.T) Host {
	t.Helper()
	root, err := home.Open(t.TempDir() + "/home")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return Host{Root: root}
}

func omtPlanTestPage(t *testing.T, plugin Plugin, h Host, req Request) Page {
	t.Helper()
	p, err := plugin.Open(t.Context(), h, req)
	if err != nil {
		t.Fatalf("%s %s: %v", plugin.ID, req.Op, err)
	}
	return p
}

func omtPlanTestAction(t *testing.T, p Page, op, input string) Request {
	t.Helper()
	for _, a := range p.Actions {
		if a.Op == op {
			return Request{Op: a.Op, Key: a.Key, Input: input}
		}
	}
	t.Fatalf("no %s action on page: %s", op, p.Text)
	return Request{}
}

func TestOMTPlannerEditsAndProgressSurviveReopen(t *testing.T) {
	h := omtPlanTestHost(t)
	open := func(r Request) Page { return omtPlanTestPage(t, plannerPlugin, h, r) }
	p := open(Request{Op: "open"})
	create := omtPlanTestAction(t, p, "create", "Ship quietly")
	p = open(create)
	p = open(omtPlanTestAction(t, p, "set-goal", "Safely roll out the API.\nDocument rollback."))
	p = open(omtPlanTestAction(t, p, "add-step", "Run canary"))
	p = open(omtPlanTestAction(t, p, "add-step", "Check error rate"))
	step := open(omtPlanTestAction(t, p, "view-step", ""))
	done := omtPlanTestAction(t, step, "done", "")
	move := omtPlanTestAction(t, step, "move-down", "")
	p = open(move)
	if _, err := plannerPlugin.Open(t.Context(), h, done); !errors.Is(err, omtPlanStale) {
		t.Fatalf("an old client changed whichever step now occupies a moved index: %v", err)
	}
	if _, err := plannerPlugin.Open(t.Context(), h, create); !errors.Is(err, omtPlanStale) {
		t.Fatalf("replaying create added another plan: %v", err)
	}
	step = open(omtPlanTestAction(t, p, "view-step", ""))
	p = open(omtPlanTestAction(t, step, "edit-step", "Check canary error rate"))
	step = open(omtPlanTestAction(t, p, "view-step", ""))
	p = open(omtPlanTestAction(t, step, "done", ""))
	p = open(omtPlanTestAction(t, p, "rename", "Canary rollout"))
	p = open(omtPlanTestAction(t, p, "open", ""))
	view := omtPlanTestAction(t, p, "view", "")

	reopened, err := home.Open(h.Root.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	h.Root = reopened
	p = open(view)
	for _, want := range []string{"Canary rollout", "1/2 steps done", "Document rollback.", "1. [done] Check canary error rate\n2. [todo] Run canary"} {
		if !strings.Contains(p.Text, want) {
			t.Fatalf("reopened plan missing %q: %s", want, p.Text)
		}
	}
	p = open(omtPlanTestAction(t, p, "delete-plan", ""))
	next := omtPlanTestAction(t, p, "create", "New plan")
	if made := open(next); !strings.Contains(made.Text, "New plan") || strings.Contains(made.Text, "Canary rollout") {
		t.Fatalf("deleting and immediately creating used stale storage: %s", made.Text)
	}
}

func TestOMTPlannerRejectsUnsafeInputAndStorage(t *testing.T) {
	h := omtPlanTestHost(t)
	p := omtPlanTestPage(t, plannerPlugin, h, Request{Op: "open"})
	for _, value := range []string{"", "two\nlines", "name\x1b[0m", strings.Repeat("x", 121)} {
		if _, err := plannerPlugin.Open(t.Context(), h, omtPlanTestAction(t, p, "create", value)); err == nil {
			t.Fatalf("accepted unsafe title %q", value)
		}
	}
	if err := home.Atomic(h.Root, "poison.json", []byte(`{"version":1,"revision":"bad","plans":[]}`)); err != nil {
		t.Fatal(err)
	}
	if err := h.Root.Symlink("poison.json", omtPlanFile); err != nil {
		t.Fatal(err)
	}
	if _, err := plannerPlugin.Open(t.Context(), h, omtPlanTestAction(t, p, "create", "Safe title")); !errors.Is(err, omtPlanStorage) {
		t.Fatalf("did not reject symlinked private store: %v", err)
	}
}

func TestOMTAdvisorAuthorizedReviewAndFollowUp(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "")
	h := omtPlanTestHost(t)
	e, err := engine.Open(h.Root)
	if err != nil {
		t.Fatal(err)
	}
	h.Engine = e
	t.Cleanup(func() { h.Engine.Stop(); h.Engine.Wait() })

	const result = "Add a rollback criterion.\n\x1b[31mCheck canary metrics."
	var discoveries, posts atomic.Int32
	seen := make(chan string, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/models":
			discoveries.Add(1)
			io.WriteString(w, `{"data":[{"id":"reviewer"}]}`)
		case "POST /v1/responses":
			posts.Add(1)
			var body struct {
				Model string `json:"model"`
				Input []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"input"`
				Tools []any `json:"tools"`
			}
			if err := json.UnmarshalRead(r.Body, &body); err != nil || body.Model != "reviewer" || len(body.Input) != 1 || body.Input[0].Role != "user" || len(body.Tools) != 0 {
				t.Errorf("unexpected review request: %+v (%v)", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			select {
			case seen <- body.Input[0].Content:
			default:
				t.Error("unexpected duplicate provider request")
			}
			payload, err := json.Marshal(result)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%s}]}]}`, payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	put := func(name, data string) {
		t.Helper()
		if err := home.Atomic(h.Root, name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	put("models.json", fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":%q,"models":["reviewer"]}}}`, srv.URL+"/v1"))
	const configured = `{"account":"lab","model":"reviewer"}`

	planner := func(r Request) Page { return omtPlanTestPage(t, plannerPlugin, h, r) }
	advisor := func(r Request) Page { return omtPlanTestPage(t, advisorPlugin, h, r) }
	p := planner(omtPlanTestAction(t, planner(Request{Op: "open"}), "create", "Inspect this plan"))
	p = planner(omtPlanTestAction(t, p, "add-step", "Run a bounded canary"))
	if page := advisor(Request{Op: "open"}); len(page.Actions) != 0 || !strings.Contains(page.Text, "omt-advisor.json") {
		t.Fatalf("review available without destination configuration: %+v", page)
	}
	put(omtAdvisorConfig, configured)
	selectPlan := omtPlanTestAction(t, advisor(Request{Op: "open"}), "select-plan", "")
	prepare := omtPlanTestAction(t, advisor(selectPlan), "prepare-review", "Focus on the canary criteria.")
	put(omtAdvisorConfig, `{"account":"lab","model":"other"}`)
	if _, err := advisorPlugin.Open(t.Context(), h, prepare); !errors.Is(err, omtAdvisorStale) {
		t.Fatalf("old approval prepared a changed destination: %v", err)
	}
	put(omtAdvisorConfig, configured)
	p = planner(omtPlanTestAction(t, p, "set-goal", "Do not disrupt existing callers."))
	if _, err := advisorPlugin.Open(t.Context(), h, prepare); !errors.Is(err, omtPlanStale) {
		t.Fatalf("old approval prepared a changed plan: %v", err)
	}
	prepare = omtPlanTestAction(t, advisor(selectPlan), "prepare-review", "Focus on the canary criteria.")
	page := advisor(prepare)
	inspect := omtPlanTestAction(t, page, "inspect-review", "")
	if got := omtPlanTestAction(t, advisor(prepare), "inspect-review", ""); got.Key != inspect.Key || len(e.List()) != 1 {
		t.Fatalf("duplicate preparation did not recover the same run: %v, %v", inspect, got)
	}
	forget := omtPlanTestAction(t, page, "forget-review", "")
	advisor(forget)
	if got := omtPlanTestAction(t, advisor(prepare), "inspect-review", ""); got.Key != inspect.Key || len(e.List()) != 1 {
		t.Fatalf("preparation did not recover the pinned run when its link was missing: %v", got)
	}
	if discoveries.Load() != 0 || posts.Load() != 0 {
		t.Fatalf("unapproved review contacted model provider: GET=%d POST=%d", discoveries.Load(), posts.Load())
	}
	v, _, err := e.Page(inspect.Key, 0, 1)
	if err != nil || v.Task.Model == nil || v.Task.Model.Agent != nil || !strings.Contains(v.Task.Model.Prompt, "Focus on the canary criteria.") {
		t.Fatalf("missing exact unapproved preview: %+v, %v", v.Task, err)
	}
	accounts, err := model.List(t.Context(), h.Root)
	if err != nil || len(accounts) != 1 || !model.ValidBinding(accounts[0].Binding) {
		t.Fatalf("missing ready account: %v, %v", accounts, err)
	}
	if _, err := e.Model(policy.Operator, v.ID, engine.ModelRequest{TaskID: v.Task.ID, Seq: v.Task.Model.Seq, Binding: accounts[0].Binding, CommandID: "authorize-review"}); err != nil {
		t.Fatal(err)
	}
	select {
	case prompt := <-seen:
		for _, want := range []string{"Run a bounded canary", "Do not disrupt existing callers.", "Focus on the canary criteria."} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("provider prompt missing %q: %q", want, prompt)
			}
		}
	default:
		t.Fatal("authorized workflow did not request review")
	}

	e.Stop()
	e.Wait()
	reopened, err := engine.Open(h.Root)
	if err != nil {
		t.Fatal(err)
	}
	h.Engine = reopened
	page = advisor(inspect)
	if !strings.Contains(page.Text, "Add a rollback criterion.") || strings.Contains(page.Text, "\x1b") {
		t.Fatalf("reopened workflow did not expose feedback: %q", page.Text)
	}
	p = planner(omtPlanTestAction(t, p, "add-step", "Stop rollout on regression"))
	page = advisor(inspect)
	if !strings.Contains(page.Text, "newer revision") {
		t.Fatalf("old feedback is not distinguished from the current plan: %s", page.Text)
	}
	follow := advisor(omtPlanTestAction(t, page, "select-plan", ""))
	if !strings.Contains(follow.Text, "Stop rollout on regression") || !strings.Contains(follow.Text, "Add a rollback criterion.") {
		t.Fatalf("follow-up preview missing current plan or prior feedback: %s", follow.Text)
	}
	feedback := advisor(omtPlanTestAction(t, follow, "prepare-review", "Check the new rollback step."))
	followRun := omtPlanTestAction(t, feedback, "inspect-review", "")
	fv, _, err := reopened.Page(followRun.Key, 0, 1)
	if err != nil || fv.Task.Model == nil || !strings.Contains(fv.Task.Model.Prompt, "Check the new rollback step.") || posts.Load() != 1 {
		t.Fatalf("follow-up did not require fresh authorization: %+v, %v, posts=%d", fv.Task, err, posts.Load())
	}
}
