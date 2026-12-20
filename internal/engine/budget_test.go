package engine_test

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/engine"
)

func TestModelBudgetSharedByChildrenAndRetries(t *testing.T) {
	t.Run("attempts", func(t *testing.T) {
		testModelBudgetSharedByChildrenAndRetries(t, `"maxModelAttempts":2`, 4096, 0)
	})
	t.Run("output tokens", func(t *testing.T) {
		testModelBudgetSharedByChildrenAndRetries(t, `"maxOutputTokens":4113`, 17, 4113)
	})
}

func testModelBudgetSharedByChildrenAndRetries(t *testing.T, limit string, lastCap, tokenLimit int) {
	t.Helper()
	doc := `{"version":1,"id":"draft",` + limit + `,"start":"fork","steps":[
		{"id":"fork","type":"parallel","children":["ask","other"],"join":"allSettled","next":"done"},
		` + modelStep + `,{"id":"asked","type":"end"},
		{"id":"other","type":"model","account":"lab","model":"demo","prompt":"Hello","next":"answered"},
		{"id":"answered","type":"end"},{"id":"done","type":"end"}]}`
	root := fresh(t)
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
			return
		}
		n := posts.Add(1)
		want := 4096
		if n == 2 {
			want = lastCap
		}
		var request struct {
			MaxOutputTokens int `json:"max_output_tokens"`
		}
		if err := json.UnmarshalRead(r.Body, &request); err != nil || request.MaxOutputTokens != want {
			t.Errorf("POST %d output-token cap = %d, want %d: %v", n, request.MaxOutputTokens, want, err)
		}
		if n == 1 {
			if tokenLimit == 0 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		}
		agentResponse(t, w, "ok")
	}))
	defer srv.Close()
	configureModel(t, root, srv.URL)
	e, v := startAgent(t, root, doc)
	if v.ModelAttemptsRemaining == nil || *v.ModelAttemptsRemaining != 2 {
		t.Fatalf("expected two available model attempts: %+v", v)
	}
	if tokenLimit != 0 && (v.OutputTokensRemaining == nil || *v.OutputTokensRemaining != tokenLimit) {
		t.Fatalf("run did not expose its initial token budget: %+v", v)
	}
	binding := modelBinding(t, root)
	request := func(id string) engine.ModelRequest {
		return engine.ModelRequest{TaskID: id, Seq: task(t, v, id).Model.Seq, Binding: binding, CommandID: id}
	}
	first, second := request("c-ask"), request("c-other")
	if _, err := e.Model(actor, v.ID, first); err != nil {
		t.Fatal(err)
	}
	e = reopen(t, root)
	v, err := e.Model(actor, v.ID, first)
	if err != nil || v.ModelAttemptsRemaining == nil || *v.ModelAttemptsRemaining != 1 || posts.Load() != 1 {
		t.Fatal("retry consumed another attempt", err)
	}
	if tokenLimit != 0 && (v.OutputTokensRemaining == nil || *v.OutputTokensRemaining != lastCap) {
		t.Fatalf("retry or restart changed the remaining reservation: %+v", v)
	}
	late := request("c-ask")
	late.CommandID = "late"
	v, err = e.Model(actor, v.ID, second)
	if err != nil || v.Status != "completed" || task(t, v, "c-other").State != "completed" || task(t, v, "c-ask").State != "failed" {
		t.Fatalf("allSettled did not retain both outcomes: %+v %v", v.Tasks, err)
	}
	e = reopen(t, root)
	if _, err := e.Model(actor, v.ID, late); !errors.Is(err, engine.ErrConflict) || posts.Load() != 2 {
		t.Fatalf("late command bypassed budget: %v, %d posts", err, posts.Load())
	}
	got := snapshot(t, e, v.ID)
	if got.ModelAttemptsRemaining == nil || *got.ModelAttemptsRemaining != 0 || len(got.Events) != len(v.Events) {
		t.Fatal("restart reset the exhausted run")
	}
	if tokenLimit != 0 && (got.OutputTokensRemaining == nil || *got.OutputTokensRemaining != 0) {
		t.Fatalf("exhausted token budget did not survive restart: %+v", got)
	}
}

func TestLastRunAttemptCannotAuthorizeAnotherTurn(t *testing.T) {
	t.Run("attempts", func(t *testing.T) {
		testLastRunReservation(t, `"maxModelAttempts":1`, "Run model attempt limit")
	})
	t.Run("output tokens", func(t *testing.T) {
		testLastRunReservation(t, `"maxOutputTokens":32`, "Run output token limit")
	})
}

func testLastRunReservation(t *testing.T, limit, message string) {
	t.Helper()
	for _, draft := range []bool{false, true} {
		doc := strings.Replace(boundedPlan, `"version":1`, `"version":1,`+limit, 1)
		if draft {
			doc = strings.Replace(doc, `"maxTurns":2`, `"maxTurns":2,"reviewFinal":true`, 1)
		}
		root := fresh(t)
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				io.WriteString(w, `{"data":[{"id":"demo"}]}`)
				return
			}
			posts.Add(1)
			if draft {
				agentResponse(t, w, `{"final":"five"}`)
			} else {
				agentResponse(t, w, `{"tool":"calculate","input":"2+3"}`)
			}
		}))
		t.Cleanup(srv.Close)
		configureModel(t, root, srv.URL)
		e, v := startAgent(t, root, doc)
		v, err := e.Model(actor, v.ID, engine.ModelRequest{TaskID: v.ID, Seq: v.Task.Model.Seq, MaxTurns: 2, Binding: modelBinding(t, root), CommandID: "go"})
		if err != nil {
			t.Fatal(err)
		}
		e = reopen(t, root)
		v = snapshot(t, e, v.ID)
		if posts.Load() != 1 {
			t.Fatal("automatic continuation exceeded run limit")
		}
		if !draft {
			if v.Status != "failed" || !bytes.Contains(v.Events[len(v.Events)-1].Payload, []byte(message)) {
				t.Fatal("missing terminal budget failure", v.Status)
			}
			continue
		}
		if v.Task.Phase != "answer" {
			t.Fatal("lost draft", v.Task)
		}
		review := engine.AgentReview{TaskID: v.ID, Seq: v.Task.Model.Seq, Decision: "revise", Feedback: "why?", CommandID: "return"}
		if _, err := e.ReviewAgent(actor, v.ID, review); !errors.Is(err, engine.ErrConflict) {
			t.Fatal("allowed revision without remaining budget", err)
		}
		review.Decision, review.Feedback, review.CommandID = "accept", "", "publish"
		v, err = e.ReviewAgent(actor, v.ID, review)
		if err != nil || v.Status != "completed" || v.Task.OutputKind != "agent" || *v.Task.Output != "five" || posts.Load() != 1 {
			t.Fatal("could not accept last draft", err)
		}
	}
}
