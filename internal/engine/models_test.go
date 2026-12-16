package engine_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"tuktuk/internal/connector"
	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
	"tuktuk/internal/policy"
)

const staticModelPrompt = "  Draft {{input.private}}.  "
const modelStep = `{"type":"model","id":"ask","account":"lab","model":"demo","prompt":"` + staticModelPrompt + `","next":"asked"}`
const modelPlan = `{"version":1,"id":"draft","start":"ask","steps":[` + modelStep + `,{"type":"end","id":"asked"}]}`
const modelSiblingPlan = `{"version":1,"id":"draft","start":"split","steps":[
 {"id":"split","type":"parallel","children":["ask","send"],"join":"allSettled","next":"done"},
 ` + modelStep + `,{"type":"end","id":"asked"},
 {"id":"send","type":"effect","action":"notify","body":{"case":"sibling"},"next":"sent"},
 {"type":"end","id":"sent"},{"type":"end","id":"done"}]}`
const modelOutput = "<script>not an instruction</script>\n\x1b[31m café"

func configureModel(t *testing.T, root *os.Root, url string) {
	t.Helper()
	cfg := fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":%q,"models":["demo"]}}}`, url+"/v1")
	if err := home.Atomic(root, "models.json", []byte(cfg)); err != nil {
		t.Fatal(err)
	}
}

func modelBinding(t *testing.T, root *os.Root) string {
	t.Helper()
	accounts, err := model.List(context.Background(), root)
	if err != nil || len(accounts) != 1 || !model.ValidBinding(accounts[0].Binding) {
		t.Fatalf("could not discover local account: %+v %v", accounts, err)
	}
	return accounts[0].Binding
}

func modelReply(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	data, err := io.ReadAll(r.Body)
	var request struct {
		Input []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"input"`
		Model string `json:"model"`
		Store *bool  `json:"store"`
	}
	if err != nil || json.Unmarshal(data, &request) != nil || len(request.Input) != 1 ||
		request.Input[0].Role != "user" || request.Input[0].Content != staticModelPrompt || request.Model != "demo" || request.Store == nil || *request.Store ||
		bytes.Contains(data, []byte("not-for-dispatch")) || bytes.Contains(data, []byte(`"tools"`)) || r.Header.Get("Authorization") != "" {
		t.Errorf("unexpected model request: %s", data)
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%s}]}]}`, mustModelJSON(t, modelOutput))
}

func mustModelJSON(t *testing.T, text string) []byte {
	t.Helper()
	out, err := json.Marshal(text)
	if err != nil {
		t.Error(err)
	}
	return out
}

func TestModelAuthorizationAndConcurrentCommands(t *testing.T) {
	root := fresh(t)
	e := reopen(t, root)
	entered, release := make(chan struct{}), make(chan struct{})
	var lists, posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			lists.Add(1)
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
		case "/v1/responses":
			switch posts.Add(1) {
			case 1:
				w.WriteHeader(http.StatusTooManyRequests)
				io.WriteString(w, `{"error":{"message":"raw upstream detail"}}`)
				return
			case 2:
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				conn.Close()
				return
			case 3:
				close(entered)
				<-release
			}
			modelReply(t, w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	configureModel(t, root, srv.URL)
	if err := home.Atomic(root, "workflows/draft.json", []byte(modelPlan)); err != nil {
		t.Fatal(err)
	}
	delivery, err := e.Deliver(connector.Route{Source: "crm", Adapter: "generic", Event: "updated", PlanID: "draft"}, connector.Event{
		Version: 1, Event: "updated", DeliveryID: "start", Payload: []byte(`{"private":"not-for-dispatch"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	v := snapshot(t, e, delivery.RunID)
	p := v.Task.Model
	if lists.Load() != 0 || posts.Load() != 0 || v.Status != "pending" || p == nil || p.Prompt != staticModelPrompt || p.Account != "lab" || p.Model != "demo" {
		t.Fatalf("bad preview or unsolicited network access: %+v", p)
	}
	c := engine.ModelRequest{TaskID: v.Task.ID, Seq: p.Seq, Binding: strings.Repeat("0", 64), CommandID: "first"}
	if _, err := e.Model("connector:crm", v.ID, c); !errors.Is(err, policy.ErrDenied) {
		t.Fatalf("connector approval was not denied: %v", err)
	}
	paused, err := e.Model(actor, v.ID, c)
	if err != nil || posts.Load() != 0 || paused.Task.Model == nil || paused.Task.Model.Seq == c.Seq || paused.Task.Model.Binding != "" ||
		!strings.Contains(paused.Task.Model.Warning, "account details changed") {
		t.Fatalf("stale binding did not pause before POST: %+v, %v", paused.Task, err)
	}
	c.Seq, c.Binding, c.CommandID = paused.Task.Model.Seq, modelBinding(t, root), "limited"
	limited, err := e.Model(actor, v.ID, c)
	if err != nil || posts.Load() != 1 || limited.Task.Model == nil || limited.Task.Model.Seq == c.Seq || limited.Task.Model.Binding != "" ||
		!strings.Contains(limited.Task.Model.Warning, "usage or rate limit") || bytes.Contains(limited.Events[len(limited.Events)-1].Payload, []byte("raw upstream detail")) {
		t.Fatalf("usage limit did not pause with a safe reason: %+v, %v", limited.Task, err)
	}
	c.Seq, c.CommandID = limited.Task.Model.Seq, "lost"
	uncertain, err := e.Model(actor, v.ID, c)
	if err != nil || posts.Load() != 2 || uncertain.Task.Model == nil || uncertain.Task.Model.Seq == c.Seq ||
		uncertain.Task.Model.Binding != c.Binding || !strings.Contains(uncertain.Task.Model.Warning, "duplicate billing") {
		t.Fatalf("lost response did not pause safely: %+v, %v", uncertain.Task, err)
	}
	c.Seq, c.CommandID = uncertain.Task.Model.Seq, "accepted"

	type result struct {
		view engine.View
		err  error
	}
	results := make(chan result, 2)
	invoke := func() {
		view, err := e.Model(actor, v.ID, c)
		results <- result{view, err}
	}
	go invoke()
	select {
	case <-entered:
	case got := <-results:
		t.Fatalf("first attempt did not dispatch: %+v, %v", got.view.Task, got.err)
	case <-time.After(5 * time.Second):
		t.Fatal("model POST was not received")
	}
	go invoke()
	conflicting := c
	conflicting.CommandID = "other"
	if _, err := e.Model(actor, v.ID, conflicting); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("another command took the live preview: %v", err)
	}
	conflicting = c
	conflicting.Binding = strings.Repeat("1", 64)
	if _, err := e.Model(actor, v.ID, conflicting); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("reused command changed its binding: %v", err)
	}
	close(release)
	for range 2 {
		got := <-results
		assertModelOutput(t, got.view.Task, got.err)
	}
	e = reopen(t, root)
	replayed, err := e.Model(actor, v.ID, c)
	assertModelOutput(t, replayed.Task, err)
	if n := posts.Load(); n != 3 {
		t.Fatalf("got %d POSTs for three authorized inference attempts", n)
	}
}

func assertModelOutput(t *testing.T, got engine.Task, err error) {
	t.Helper()
	if err != nil || got.State != "completed" || got.Model != nil || got.Output == nil || *got.Output != modelOutput {
		t.Fatalf("bad model output: %+v, %v", got, err)
	}
}

func TestModelCrashDoesNotSendAgain(t *testing.T) {
	if path := os.Getenv("TUKTUK_TEST_MODEL_CRASH_ROOT"); path != "" {
		root, err := home.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		e := reopen(t, root)
		v, err := e.Start(actor, engine.Start{PlanID: "draft", Input: []byte(`{"private":"not-for-dispatch"}`), CommandID: "start"})
		if err != nil {
			t.Fatal(err)
		}
		child := task(t, v, "c-ask")
		if child.Model == nil || task(t, v, "c-send").State != "completed" {
			t.Fatal("fork did not settle at the model turn")
		}
		c := engine.ModelRequest{TaskID: child.ID, Seq: child.Model.Seq, Binding: modelBinding(t, root), CommandID: "first"}
		_, err = e.Model(actor, v.ID, c)
		t.Fatal("worker returned before interruption", err)
	}

	root := fresh(t)
	reopen(t, root)
	writeModelPlan(t, root, modelSiblingPlan)
	entered, release := make(chan struct{}), make(chan struct{})
	var lists, models, effects atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			lists.Add(1)
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
		case "/v1/responses":
			if models.Add(1) == 1 {
				close(entered)
				<-release
			}
			modelReply(t, w, r)
		case "/notify":
			effects.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	defer close(release)
	configureModel(t, root, srv.URL)
	configureEffect(t, root, srv.URL, "manual")

	cmd := exec.Command(os.Args[0], "-test.run=^TestModelCrashDoesNotSendAgain$")
	cmd.Env = append(os.Environ(), "TUKTUK_TEST_MODEL_CRASH_ROOT="+root.Name())
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		cmd.Process.Kill()
		cmd.Wait()
		t.Fatal("no in-flight model POST", output.String())
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("worker did not crash in inference: %v %s", err, output.String())
	}

	priorLists := lists.Load()
	reopen(t, root)
	e := reopen(t, root)
	runs := e.List()
	if len(runs) != 1 {
		t.Fatal(runs)
	}
	v := snapshot(t, e, runs[0].ID)
	child := task(t, v, "c-ask")
	if effects.Load() != 1 || models.Load() != 1 || lists.Load() != priorLists || task(t, v, "c-send").State != "completed" {
		t.Fatal("recovery did not preserve finished sibling work or sent another model request")
	}
	p := child.Model
	if v.Status != "pending" || p == nil || !model.ValidBinding(p.Binding) || !strings.Contains(p.Warning, "duplicate billing") {
		t.Fatalf("missing uncertain retry warning: %+v", child)
	}
	c := engine.ModelRequest{TaskID: child.ID, Seq: p.Seq, Binding: strings.Repeat("0", 64), CommandID: "retry"}
	if _, err := e.Model(actor, v.ID, c); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("uncertain retry changed account binding: %v", err)
	}
	c.Binding, c.CommandID = p.Binding, "first"
	if _, err := e.Model(actor, v.ID, c); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("uncertain retry reused authorization: %v", err)
	}
	c.CommandID = "retry"
	done, err := e.Model(actor, v.ID, c)
	assertModelOutput(t, task(t, done, child.ID), err)
	if done.Status != "completed" || models.Load() != 2 || effects.Load() != 1 {
		t.Fatal("fresh authorization did not finish only the model child")
	}
}

func TestModelAncestorCancellation(t *testing.T) {
	for _, stage := range []string{"catalog", "inference"} {
		t.Run(stage, func(t *testing.T) {
			root := fresh(t)
			e := reopen(t, root)
			writeModelPlan(t, root, modelSiblingPlan)
			entered, release := make(chan struct{}), make(chan struct{})
			hold := func(r *http.Request) {
				close(entered)
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}
			var lists, posts, effects atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/models":
					if lists.Add(1) == 2 && stage == "catalog" {
						hold(r)
					}
					io.WriteString(w, `{"data":[{"id":"demo"}]}`)
				case "/v1/responses":
					if posts.Add(1) == 1 && stage == "inference" {
						hold(r)
					}
				case "/notify":
					effects.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			defer close(release)
			configureModel(t, root, srv.URL)
			configureEffect(t, root, srv.URL, "manual")
			v, err := e.Start(actor, engine.Start{PlanID: "draft", Input: []byte(`{}`), CommandID: "start"})
			if err != nil {
				t.Fatal(err)
			}
			child := task(t, v, "c-ask")
			if child.Model == nil {
				t.Fatal("missing child model preview")
			}
			c := engine.ModelRequest{TaskID: child.ID, Seq: child.Model.Seq, Binding: modelBinding(t, root), CommandID: "first"}
			modelDone := make(chan error, 1)
			go func() {
				_, err := e.Model(actor, v.ID, c)
				modelDone <- err
			}()
			select {
			case <-entered:
			case err := <-modelDone:
				t.Fatal("expected an in-flight request", err)
			case <-time.After(5 * time.Second):
				t.Fatal("provider did not receive request")
			}
			cancelDone := make(chan error, 1)
			go func() {
				_, err := e.Cancel(actor, v.ID, engine.CancelRequest{TaskID: v.ID, CommandID: "cancel"})
				cancelDone <- err
			}()
			select {
			case err := <-cancelDone:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("cancel waited for the provider instead of stopping the request")
			}
			if err := <-modelDone; err != nil {
				t.Fatal(err)
			}
			replayed := snapshot(t, reopen(t, root), v.ID)
			if replayed.Status != "cancelled" || task(t, replayed, child.ID).State != "cancelled" ||
				task(t, replayed, "c-send").State != "completed" || effects.Load() != 1 {
				t.Fatalf("restart lost cancellation or sibling work: %+v", replayed.Tasks)
			}
			uncertain := false
			for _, event := range replayed.Events {
				var payload struct {
					Kind string `json:"kind"`
				}
				if json.Unmarshal(event.Payload, &payload) == nil && payload.Kind == "model.uncertain" {
					uncertain = true
				}
			}
			var wantPosts int32
			if stage == "inference" {
				wantPosts = 1
			}
			if posts.Load() != wantPosts || uncertain != (wantPosts == 1) {
				t.Fatalf("cancelled during %s: %d POSTs, uncertain billing = %v", stage, posts.Load(), uncertain)
			}
		})
	}
}

func writeModelPlan(t *testing.T, root *os.Root, doc string) {
	t.Helper()
	if err := home.Atomic(root, "workflows/draft.json", []byte(doc)); err != nil {
		t.Fatal(err)
	}
}
