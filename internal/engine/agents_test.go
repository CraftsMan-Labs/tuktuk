package engine_test

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/store"
)

const agentGoal = "Find the sum."
const boundedStep = `{"id":"ask","type":"agent","account":"lab","model":"demo","prompt":"` + agentGoal + `","tools":["calculate"],"maxTurns":2,"next":"asked"}`
const boundedPlan = `{"version":1,"id":"draft","start":"ask","steps":[` + boundedStep + `,{"id":"asked","type":"end"}]}`
const boundedFork = `{"version":1,"id":"draft","start":"split","steps":[
 {"id":"split","type":"parallel","children":["ask","sibling"],"join":"allSettled","next":"done"},
 ` + boundedStep + `,{"id":"asked","type":"end"},{"id":"sibling","type":"end"},{"id":"done","type":"end"}]}`

var sumObservation = agent.Observation{Tool: "calculate", Input: "2+3", Result: "5"}

func startAgent(t *testing.T, root *os.Root, doc string) (*engine.Engine, engine.View) {
	t.Helper()
	e := reopen(t, root)
	writeModelPlan(t, root, doc)
	v, err := e.Start(actor, engine.Start{PlanID: "draft", Input: []byte(`{"private":"not-for-dispatch"}`), CommandID: "start"})
	if err != nil {
		t.Fatal(err)
	}
	return e, v
}

func agentResponse(t *testing.T, w http.ResponseWriter, text string) {
	t.Helper()
	fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%s}]}]}`, mustModelJSON(t, text))
}

func agentKind(t *testing.T, event store.Event) (kind string) {
	t.Helper()
	var c struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(event.Payload, &c); err != nil {
		t.Fatal(err)
	}
	return c.Kind
}

func TestAgentRecoveryPrefixes(t *testing.T) {
	root := fresh(t)
	var catalogs, posts atomic.Int32
	prompts := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v1/models":
			catalogs.Add(1)
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
		case "/v1/responses":
			input, err := io.ReadAll(req.Body)
			var body struct {
				Input []struct {
					Content string `json:"content"`
				} `json:"input"`
			}
			if err != nil || json.Unmarshal(input, &body) != nil || len(body.Input) != 1 || bytes.Contains(input, []byte("not-for-dispatch")) {
				t.Errorf("invalid provider request: %s", input)
				w.WriteHeader(400)
				return
			}
			prompts <- body.Input[0].Content
			if posts.Add(1) == 1 {
				agentResponse(t, w, `{"tool":"calculate","input":"2+3"}`)
			} else {
				agentResponse(t, w, `{"final":"five"}`)
			}
		default:
			http.NotFound(w, req)
		}
	}))
	defer srv.Close()
	configureModel(t, root, srv.URL)
	e, start := startAgent(t, root, boundedPlan)
	p := start.Task.Model
	if p == nil || p.Agent == nil || p.Agent.Turn != 1 || p.Agent.MaxTurns != 2 || len(p.Agent.History) != 0 {
		t.Fatalf("missing initial agent preview: %+v", p)
	}
	command := engine.ModelRequest{TaskID: start.ID, Seq: p.Seq, Binding: modelBinding(t, root), CommandID: "approve"}
	if _, err := e.Model(actor, start.ID, command); !errors.Is(err, engine.ErrConflict) || posts.Load() != 0 {
		t.Fatalf("old client authorized multiple attempts: %v", err)
	}
	command.MaxTurns = 2
	finished, err := e.Model(actor, start.ID, command)
	if err != nil || finished.Status != "completed" || finished.Task.Output == nil || *finished.Task.Output != "five" || posts.Load() != 2 {
		t.Fatalf("agent failed to complete in two attempts: %+v, %v", finished.Task, err)
	}
	if first, second := <-prompts, <-prompts; first != p.Prompt || second != agent.CurrentProtocol.TurnPrompt(agentGoal, []string{"calculate"}, []agent.Observation{sumObservation}, 2, 2) {
		t.Fatalf("sent unexpected prompts: %q, %q", first, second)
	}
	conflict := command
	conflict.MaxTurns++
	if _, err := e.Model(actor, start.ID, conflict); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("reused command changed the attempt budget: %v", err)
	}
	var first, observed, last int
	for i, event := range finished.Events {
		switch agentKind(t, event) {
		case "agent.intent":
			if first == 0 {
				first = i + 1
			}
			last = i + 1
		case "agent.observed":
			observed = i + 1
		}
	}
	if first == 0 || observed <= first || last <= observed {
		t.Fatalf("missing durable agent checkpoints: %d, %d, %d", first, observed, last)
	}
	path := "runs/" + start.ID + "/events.jsonl"
	data, err := root.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.SplitAfter(data, []byte{'\n'})
	writePrefix := func(t *testing.T, n int) *os.Root {
		t.Helper()
		recovered := fresh(t)
		configureModel(t, recovered, srv.URL)
		if err := home.Dir(recovered, "runs"); err != nil {
			t.Fatal(err)
		}
		if err := recovered.Mkdir("runs/"+start.ID, 0700); err != nil {
			t.Fatal(err)
		}
		if err := recovered.WriteFile(path, bytes.Join(lines[:n], nil), 0600); err != nil {
			t.Fatal(err)
		}
		return recovered
	}
	for _, tc := range []struct {
		name      string
		end       int
		history   []agent.Observation
		uncertain bool
	}{
		{"after-first-intent", first, nil, true},
		{"after-observation", observed, []agent.Observation{sumObservation}, false},
		{"after-last-intent", last, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recovered := writePrefix(t, tc.end)
			oldPosts, oldCatalogs := posts.Load(), catalogs.Load()
			e := reopen(t, recovered)
			v := snapshot(t, e, start.ID)
			duplicate, err := e.Model(actor, v.ID, command)
			if err != nil || len(duplicate.Events) != len(v.Events) || posts.Load() != oldPosts || catalogs.Load() != oldCatalogs {
				t.Fatalf("reopen or duplicate dispatched work: %+v, %v", duplicate.Task, err)
			}
			if tc.end == last {
				payload := v.Events[len(v.Events)-1].Payload
				if v.Status != "failed" || v.Task.Model != nil || !bytes.Contains(payload, []byte("duplicate billing")) || !bytes.Contains(payload, []byte("all 2 model attempts")) {
					t.Fatalf("uncertain attempt did not consume last budget: %+v, %s", v.Task, payload)
				}
				return
			}
			p := v.Task.Model
			if v.Status != "pending" || p == nil || p.Agent == nil || p.Agent.Turn != 2 || p.Seq == command.Seq || p.Binding != command.Binding ||
				!slices.Equal(p.Agent.History, tc.history) || strings.Contains(p.Warning, "duplicate billing") != tc.uncertain {
				t.Fatalf("wrong recovery preview: %+v", p)
			}
			retry := engine.ModelRequest{TaskID: v.ID, Seq: p.Seq, Binding: strings.Repeat("0", 64), CommandID: "continue", MaxTurns: 2}
			if _, err := e.Model(actor, v.ID, retry); !errors.Is(err, engine.ErrConflict) {
				t.Fatalf("continuation took another account binding: %v", err)
			}
			retry.Binding = p.Binding
			v, err = e.Model(actor, v.ID, retry)
			if err != nil || v.Status != "completed" || posts.Load() != oldPosts+1 || <-prompts != p.Prompt {
				t.Fatalf("continuation did not send the exact preview once: %+v, %v", v.Task, err)
			}
		})
	}
	t.Run("forged-observation", func(t *testing.T) {
		recovered := writePrefix(t, observed-1)
		payload := finished.Events[observed-1].Payload.Clone()
		payload = bytes.Replace(payload, []byte(`"result":"5"`), []byte(`"result":"6"`), 1)
		if _, err := store.Append(recovered, start.ID, finished.Events[:observed-1], "task.transition", payload); err != nil {
			t.Fatal(err)
		}
		if _, err := engine.Open(recovered); !errors.Is(err, engine.ErrConflict) {
			t.Fatalf("replay accepted an incorrect calculation: %v", err)
		}
	})
	t.Run("forged-final-turn-observation", func(t *testing.T) {
		recovered := writePrefix(t, last)
		payload := finished.Events[observed-1].Payload
		payload = bytes.Replace(payload, []byte(fmt.Sprintf(`"intentSeq":%d`, first)), []byte(fmt.Sprintf(`"intentSeq":%d`, last)), 1)
		payload = bytes.Replace(payload, []byte(`"turn":1`), []byte(`"turn":2`), 1)
		if _, err := store.Append(recovered, start.ID, finished.Events[:last], "task.transition", payload); err != nil {
			t.Fatal(err)
		}
		if _, err := engine.Open(recovered); !errors.Is(err, engine.ErrConflict) {
			t.Fatalf("replay accepted a tool request on the final attempt: %v", err)
		}
	})
}

func TestAgentChildCancellationOrGrantRevocation(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		name := "cancel-live-second-turn"
		if revoke {
			name = "revoke-before-second-turn"
		}
		t.Run(name, func(t *testing.T) {
			root := fresh(t)
			entered, release := make(chan struct{}), make(chan struct{})
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/v1/models":
					io.WriteString(w, `{"data":[{"id":"demo"}]}`)
				case "/v1/responses":
					if posts.Add(1) == 1 {
						if revoke {
							close(entered)
							<-release
						}
						agentResponse(t, w, `{"tool":"calculate","input":"2+3"}`)
						return
					}
					if !revoke {
						close(entered)
						select {
						case <-req.Context().Done():
						case <-release:
						}
					}
					agentResponse(t, w, `{"final":"late answer"}`)
				default:
					http.NotFound(w, req)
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
			e, v := startAgent(t, root, boundedFork)
			child := task(t, v, "c-ask")
			if child.Model == nil || child.Model.Agent == nil {
				t.Fatalf("missing child agent preview: %+v", child)
			}
			c := engine.ModelRequest{TaskID: child.ID, Seq: child.Model.Seq, Binding: modelBinding(t, root), CommandID: "approve", MaxTurns: 2}
			modelDone := make(chan error, 1)
			go func() {
				_, err := e.Model(actor, v.ID, c)
				modelDone <- err
			}()
			select {
			case <-entered:
			case err := <-modelDone:
				t.Fatalf("agent did not reach gated request: %v", err)
			case <-time.After(3 * time.Second):
				t.Fatal("agent did not reach gated request")
			}
			wantState, wantPosts, reason := "cancelled", int32(2), `"kind":"agent.uncertain"`
			if revoke {
				grant := fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":%q,"models":["replacement"]}}}`, srv.URL+"/v1")
				if err := home.Atomic(root, "models.json", []byte(grant)); err != nil {
					t.Fatal(err)
				}
				close(release)
				wantState, wantPosts, reason = "failed", 1, `"modelFailure":"not_granted"`
			} else {
				live := task(t, snapshot(t, e, v.ID), child.ID)
				if live.Phase != "infer" || live.Model == nil || live.Model.Agent == nil || live.Model.Agent.Turn != 2 || !slices.Equal(live.Model.Agent.History, []agent.Observation{sumObservation}) {
					t.Fatalf("missing live second-turn preview: %+v", live)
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
					t.Fatal("cancel did not stop the live model request")
				}
			}
			select {
			case err := <-modelDone:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("agent did not settle")
			}
			got := snapshot(t, reopen(t, root), v.ID)
			if child = task(t, got, child.ID); child.State != wantState || child.Output != nil || posts.Load() != wantPosts || task(t, got, "c-sibling").State != "completed" {
				t.Fatalf("agent crossed stop boundary: %+v (%d POSTs)", got.Tasks, posts.Load())
			}
			if !slices.ContainsFunc(got.Events, func(e store.Event) bool { return bytes.Contains(e.Payload, []byte(reason)) }) {
				t.Fatalf("missing journal reason %s", reason)
			}
		})
	}
}

func TestAgentStopsBeforeSendingOversizedHistory(t *testing.T) {
	root := fresh(t)
	var posts atomic.Int32
	reply := `{"tool":"text_stats","input":` + string(mustModelJSON(t, strings.Repeat("\x00", 512))) + `}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v1/models":
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
		case "/v1/responses":
			posts.Add(1)
			agentResponse(t, w, reply)
		default:
			http.NotFound(w, req)
		}
	}))
	defer srv.Close()
	configureModel(t, root, srv.URL)
	doc := strings.Replace(boundedPlan, `"`+agentGoal+`"`, string(mustModelJSON(t, strings.Repeat("\x00", 2400))), 1)
	doc = strings.Replace(doc, `"calculate"`, `"text_stats"`, 1)
	e, v := startAgent(t, root, doc)
	p := v.Task.Model
	if p == nil || p.Agent == nil {
		t.Fatalf("missing initial preview: %+v", v.Task)
	}
	c := engine.ModelRequest{TaskID: v.ID, Seq: p.Seq, Binding: modelBinding(t, root), CommandID: "approve", MaxTurns: 2}
	got, err := e.Model(actor, v.ID, c)
	if err != nil || got.Status != "failed" || posts.Load() != 1 {
		t.Fatalf("oversized history did not stop the agent: %+v, %v", got.Task, err)
	}
	got = snapshot(t, reopen(t, root), v.ID)
	last := got.Events[len(got.Events)-1].Payload
	if got.Status != "failed" || !bytes.Contains(last, []byte(`"modelFailure":"agent_prompt_limit"`)) || bytes.Contains(last, []byte(`"intentSeq"`)) {
		t.Fatalf("expected input limit failure before another attempt: %s", last)
	}
}

func TestAgentRejectsInvalidRepliesWithoutContinuing(t *testing.T) {
	const calculate = `{"tool":"calculate","input":"2+3"}`
	for _, tc := range []struct {
		name         string
		replies      []string
		reason       string
		observations int
	}{
		{"tool-on-final-turn", []string{calculate, calculate}, "agent_budget_exhausted", 1},
		{"unlisted-tool", []string{`{"tool":"text_stats","input":"hello"}`}, "agent_tool_denied", 0},
		{"malformed-reply", []string{`{"final":"ok","reasoning":"never store this"}`}, "agent_invalid_reply", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fresh(t)
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/v1/models":
					io.WriteString(w, `{"data":[{"id":"demo"}]}`)
				case "/v1/responses":
					i := int(posts.Add(1)) - 1
					if i >= len(tc.replies) {
						t.Error("unexpected additional agent call")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					agentResponse(t, w, tc.replies[i])
				default:
					http.NotFound(w, req)
				}
			}))
			defer srv.Close()
			configureModel(t, root, srv.URL)
			e, v := startAgent(t, root, boundedPlan)
			p := v.Task.Model
			c := engine.ModelRequest{TaskID: v.ID, Seq: p.Seq, Binding: modelBinding(t, root), CommandID: "approve", MaxTurns: 2}
			failed, err := e.Model(actor, v.ID, c)
			if err != nil || failed.Status != "failed" || failed.Task.Model != nil || failed.Task.Output != nil {
				t.Fatalf("agent did not fail terminally: %+v, %v", failed.Task, err)
			}
			got := snapshot(t, reopen(t, root), v.ID)
			observations := 0
			for _, event := range got.Events {
				if bytes.Contains(event.Payload, []byte("never store this")) {
					t.Fatal("journal exposed rejected model text")
				}
				if agentKind(t, event) == "agent.observed" {
					observations++
				}
			}
			if got.Status != "failed" || len(got.Events) != len(failed.Events) || observations != tc.observations ||
				int(posts.Load()) != len(tc.replies) || !bytes.Contains(got.Events[len(got.Events)-1].Payload, []byte(`"modelFailure":"`+tc.reason+`"`)) {
				t.Fatalf("wrong failed replay: %+v, %d observations, %d posts", got.Task, observations, posts.Load())
			}
		})
	}
}
