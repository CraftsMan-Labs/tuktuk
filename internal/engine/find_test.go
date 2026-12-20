package engine_test

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/pathsearch"
	"tuktuk/internal/policy"
	"tuktuk/internal/store"
)

const findInput = `{"kind":"folder","name":"notes"}`
const privateText = "Folder: /home/example/private/notes"

func findReview(t *testing.T, root *os.Root, url string) (*engine.Engine, engine.View, engine.FindDecision) {
	t.Helper()
	configureModel(t, root, url)
	req := engine.ChatRequest{CommandID: "chat", Account: "lab", Model: "demo", Prompt: `["locate notes"]`, Tools: []string{"find_path"}, MaxTurns: 2}
	e, start, consent := nativeChat(t, root, req)
	v, err := e.Model(actor, start.ID, consent)
	if err != nil || v.Status != "pending" || v.Task.Phase != "find" || v.Task.Model == nil || v.Task.Model.Agent == nil {
		t.Fatalf("find did not pause without results: %+v, %v", v.Task, err)
	}
	p := v.Task.Model
	want := agent.Observation{Tool: "find_path", Input: findInput, CallID: "locate.1"}
	if p.Binding != consent.Binding || p.Seq == consent.Seq || p.Prompt != req.Prompt || p.Agent.Find == nil || *p.Agent.Find != want ||
		len(p.Agent.History) != 0 || len(v.Task.ToolCalls) != 0 {
		t.Fatalf("find review is not bound to its intent: %+v", p)
	}
	return e, v, engine.FindDecision{RunID: v.ID, TaskID: v.ID, Seq: p.Seq, CommandID: "find", Scope: "home"}
}

func TestFindDecisionReplayDoesNotRescanOrDisclose(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "")
	root := fresh(t)
	srv, posts, catalogs := nativeProvider(t, func(w http.ResponseWriter, turn int32, req nativeRequest) {
		if turn == 1 {
			nativeCall(t, w, "locate.1", "find_path", findInput)
			return
		}
		if len(req.Tools) != 0 || len(req.Input) != 3 || req.Input[1].ID != "locate.1" || req.Input[2] != (responsesItem{Type: "function_call_output", ID: "locate.1", Output: agent.FindPrivate}) {
			t.Errorf("model saw more than the fixed private receipt: %+v", req)
		}
		agentResponse(t, w, "I can't see the results.")
	})
	_, waiting, c := findReview(t, root, srv.URL)
	counts := [2]int32{posts.Load(), catalogs.Load()}
	e := reopen(t, root)
	if [2]int32{posts.Load(), catalogs.Load()} != counts || snapshot(t, e, c.RunID).Task.Phase != "find" {
		t.Fatal("restart consumed unanswered review or contacted model")
	}
	if items := e.Activity("", 0, 10, true).Items; len(items) != 1 || items[0].ID != c.RunID || items[0].Phase != "find" || !items[0].Decision {
		t.Fatalf("review not discoverable in decision activity: %+v", items)
	}
	var scans int
	scan := func(_ context.Context, q pathsearch.Query) (string, error) {
		scans++
		if q != (pathsearch.Query{Kind: "folder", Name: "notes"}) {
			t.Errorf("scanner did not get the pinned query: %+v", q)
		}
		return privateText, nil
	}
	if _, _, err := e.DecideFind("connector:wrong", c, scan); !errors.Is(err, policy.ErrDenied) {
		t.Fatal("source could decide local Find", err)
	}
	wrong := c
	wrong.Seq--
	if _, _, err := e.DecideFind(actor, wrong, scan); !errors.Is(err, engine.ErrConflict) || scans != 0 {
		t.Fatal("stale or unauthorized decision scanned", err)
	}
	v, text, err := e.DecideFind(actor, c, scan)
	want := agent.Observation{Tool: "find_path", Input: findInput, CallID: "locate.1", Result: agent.FindPrivate}
	if err != nil || text != privateText || scans != 1 || v.Status != "completed" || posts.Load() != 2 || !slices.Equal(v.Task.ToolCalls, []agent.Observation{want}) {
		t.Fatalf("wrong decision outcome: %+v, %q, %v", v.Task, text, err)
	}
	var decided, finished int
	for _, event := range v.Events {
		switch agentKind(t, event) {
		case "agent.find_decided":
			decided = event.Seq
		case "agent.find_finished":
			finished = event.Seq
		}
		if bytes.Contains(event.Payload, []byte(privateText)) {
			t.Fatal("private scan text escaped to journal")
		}
	}
	if decided <= waiting.LastSeq || finished <= decided {
		t.Fatal("missing durable decision/outcome boundaries")
	}
	assertReceipt := func(t *testing.T, e *engine.Engine) engine.View {
		t.Helper()
		before := [2]int32{posts.Load(), catalogs.Load()}
		v, text, err := e.DecideFind(actor, c, scan)
		if err != nil || text != "" || scans != 1 || [2]int32{posts.Load(), catalogs.Load()} != before {
			t.Fatalf("receipt replay repeated I/O or disclosed data: %q, %v", text, err)
		}
		conflict := c
		conflict.Scope = "machine"
		if _, _, err := e.DecideFind(actor, conflict, scan); !errors.Is(err, engine.ErrConflict) {
			t.Fatal("reused approval command changed scope", err)
		}
		return v
	}
	assertReceipt(t, reopen(t, root))
	path := "runs/" + c.RunID + "/events.jsonl"
	journal, err := root.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.SplitAfter(journal, []byte{'\n'})
	for _, tc := range []struct {
		name   string
		seq    int
		result string
	}{
		{"during-scan", decided, agent.FindIncomplete},
		{"after-scan", finished, agent.FindPrivate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recovered := fresh(t)
			configureModel(t, recovered, srv.URL)
			if err := home.Dir(recovered, "runs/"+c.RunID); err != nil {
				t.Fatal(err)
			}
			if err := recovered.WriteFile(path, bytes.Join(lines[:tc.seq], nil), 0600); err != nil {
				t.Fatal(err)
			}
			before := [2]int32{posts.Load(), catalogs.Load()}
			v := assertReceipt(t, reopen(t, recovered))
			o := want
			o.Result = tc.result
			if v.Task.Phase != "model" || v.Task.Model == nil || v.Task.Model.Binding != waiting.Task.Model.Binding || v.Task.Model.Prompt != waiting.Task.Model.Prompt ||
				!slices.Equal(v.Task.ToolCalls, []agent.Observation{o}) || [2]int32{posts.Load(), catalogs.Load()} != before {
				t.Fatalf("restart did not require fresh model consent: %+v", v.Task)
			}
			if tc.seq == decided {
				forged := bytes.Replace(v.Events[tc.seq].Payload, []byte(agent.FindIncomplete), []byte(privateText), 1)
				if err := recovered.WriteFile(path, bytes.Join(lines[:tc.seq], nil), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := store.Append(recovered, c.RunID, v.Events[:tc.seq], "task.transition", jsontext.Value(forged)); err != nil {
					t.Fatal(err)
				}
				if _, err := engine.Open(recovered); !errors.Is(err, engine.ErrConflict) {
					t.Fatalf("replay accepted forged private observation: %v", err)
				}
			}
		})
	}
}

func TestFindDecisionRespectsRevocationAndCancellation(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "")
	for _, scenario := range []string{"reject", "binding-changed", "cancel-review", "cancel-scan"} {
		t.Run(scenario, func(t *testing.T) {
			root := fresh(t)
			srv, posts, _ := nativeProvider(t, func(w http.ResponseWriter, turn int32, req nativeRequest) {
				if turn == 1 {
					nativeCall(t, w, "locate.1", "find_path", findInput)
					return
				}
				if scenario != "reject" || len(req.Input) != 3 || req.Input[2].Output != agent.FindDeclined {
					t.Errorf("invalid continuation: %+v", req)
				}
				agentResponse(t, w, "Search declined.")
			})
			e, _, c := findReview(t, root, srv.URL)
			enter := make(chan struct{})
			var scans atomic.Int32
			scan := func(ctx context.Context, _ pathsearch.Query) (string, error) {
				scans.Add(1)
				if scenario == "cancel-scan" {
					close(enter)
					select {
					case <-ctx.Done():
						return privateText, ctx.Err()
					case <-time.After(3 * time.Second):
						t.Error("run cancellation did not reach scanner")
					}
				}
				return privateText, nil
			}
			cancel := engine.CancelRequest{TaskID: c.TaskID, CommandID: "cancel"}
			switch scenario {
			case "reject":
				c.Scope = "reject"
				v, text, err := e.DecideFind(actor, c, scan)
				if err != nil || text != "" || scans.Load() != 0 || posts.Load() != 2 || v.Status != "completed" ||
					len(v.Task.ToolCalls) != 1 || v.Task.ToolCalls[0].Result != agent.FindDeclined {
					t.Fatalf("rejection scanned or did not resume: %+v, %q, %v", v.Task, text, err)
				}
			case "binding-changed":
				// Keep the provider reachable, but change the bound grant.
				if err := home.Atomic(root, "models.json", []byte(`{"accounts":{}}`)); err != nil {
					t.Fatal(err)
				}
				v, text, err := e.DecideFind(actor, c, scan)
				if err != nil || text != "" || scans.Load() != 0 || posts.Load() != 1 || v.Task.Phase != "model" ||
					len(v.Task.ToolCalls) != 1 || v.Task.ToolCalls[0].Result != agent.FindIncomplete {
					t.Fatalf("stale binding authorized a scan: %+v, %q, %v", v.Task, text, err)
				}
			case "cancel-review":
				v, err := e.Cancel(actor, c.RunID, cancel)
				if err != nil || v.Status != "cancelled" {
					t.Fatalf("could not cancel pending Find: %+v, %v", v.Task, err)
				}
				if _, text, err := e.DecideFind(actor, c, scan); !errors.Is(err, engine.ErrConflict) || text != "" || scans.Load() != 0 || posts.Load() != 1 {
					t.Fatalf("canceled review accepted a decision: %q, %v", text, err)
				}
			case "cancel-scan":
				done := make(chan struct{})
				go func() {
					defer close(done)
					v, text, err := e.DecideFind(actor, c, scan)
					if err != nil || text != "" || v.Status != "cancelled" {
						t.Errorf("canceled scan disclosed or resumed: %+v, %q, %v", v.Task, text, err)
					}
				}()
				select {
				case <-enter:
				case <-time.After(3 * time.Second):
					t.Error("scan did not start")
				}
				v, err := e.Cancel(actor, c.RunID, cancel)
				<-done
				if err != nil || v.Status != "cancelled" || posts.Load() != 1 || scans.Load() != 1 {
					t.Fatalf("scan cancellation failed: %+v, %v", v.Task, err)
				}
			}
		})
	}
}

const fileFindInput = `{"kind":"file","name":"demo.go"}`

func fileFindReview(t *testing.T, root *os.Root, url string, turns int) (*engine.Engine, engine.FindDecision) {
	t.Helper()
	configureModel(t, root, url)
	e, start, consent := nativeChat(t, root, engine.ChatRequest{
		CommandID: "file-chat", Account: "lab", Model: "demo", Prompt: `["explain demo.go"]`,
		Tools: []string{"find_path"}, MaxTurns: turns,
	})
	v, err := e.Model(actor, start.ID, consent)
	if err != nil || v.Task.Phase != "find" {
		t.Fatalf("file proposal did not wait for approval: %+v, %v", v.Task, err)
	}
	return e, engine.FindDecision{RunID: v.ID, TaskID: v.ID, Seq: v.Task.Model.Seq, CommandID: "share", Scope: "share", Token: "opaque-preview-token"}
}

func TestFindDisclosureCommitsOnceAndFencesRestart(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "")
	root := fresh(t)
	const source = "package demo\nconst approved = true\n"
	result := pathsearch.SharedPrefix + source
	srv, posts, catalogs := nativeProvider(t, func(w http.ResponseWriter, turn int32, req nativeRequest) {
		switch turn {
		case 1:
			nativeCall(t, w, "file.1", "find_path", fileFindInput)
		case 2:
			if len(req.Input) != 3 || req.Input[2] != (responsesItem{Type: "function_call_output", ID: "file.1", Output: result}) {
				t.Errorf("provider did not receive the exact approved observation: %+v", req.Input)
			}
			nativeCall(t, w, "file.2", "find_path", fileFindInput)
		case 3:
			if len(req.Input) != 5 || req.Input[4] != (responsesItem{Type: "function_call_output", ID: "file.2", Output: agent.FindPrivate}) {
				t.Errorf("provider did not receive only a private status for the second proposal: %+v", req.Input)
			}
			agentResponse(t, w, "Explained.")
		default:
			t.Errorf("unexpected provider turn %d", turn)
		}
	})
	_, c := fileFindReview(t, root, srv.URL, 3)
	e := reopen(t, root)
	if _, _, err := e.PendingFind("connector:wrong", c.RunID, c.TaskID, c.Seq); !errors.Is(err, policy.ErrDenied) {
		t.Fatal("source could review a pending file", err)
	}
	if _, _, err := e.PendingFind(actor, c.RunID, c.TaskID, c.Seq-1); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("stale proposal could be reviewed", err)
	}
	if q, mode, err := e.PendingFind(actor, c.RunID, c.TaskID, c.Seq); err != nil || mode != "ask" || q != (pathsearch.Query{Kind: "file", Name: "demo.go"}) {
		t.Fatalf("wrong authorized proposal: %+v %q %v", q, mode, err)
	}
	var calls int
	resolve := func(_ context.Context, mode string) (string, error) {
		calls++
		if mode != "ask" {
			t.Errorf("wrong bound sharing mode %q", mode)
		}
		return result, nil
	}
	valid := func() bool { return true }
	v, text, err := e.DecideFindDisclosure(actor, c, resolve, valid)
	want := agent.Observation{Tool: "find_path", Input: fileFindInput, CallID: "file.1", Result: result}
	if err != nil || text != "" || calls != 1 || posts.Load() != 2 || v.Task.Phase != "find" ||
		!slices.Equal(v.Task.ToolCalls, []agent.Observation{want}) {
		t.Fatalf("approved observation did not commit exactly once: %+v %q %v", v.Task, text, err)
	}
	var decided int
	for _, event := range v.Events {
		if agentKind(t, event) == "agent.find_decided" {
			decided = event.Seq
		}
		if bytes.Contains(event.Payload, []byte(c.Token)) {
			t.Fatal("approval token leaked into the journal")
		}
	}
	if decided == 0 {
		t.Fatal("missing durable disclosure receipt")
	}
	counts := [2]int32{posts.Load(), catalogs.Load()}
	if _, text, err := e.DecideFindDisclosure(actor, c, resolve, nil); err != nil || text != "" || calls != 1 ||
		[2]int32{posts.Load(), catalogs.Load()} != counts {
		t.Fatalf("duplicate disclosure repeated I/O: %q %v", text, err)
	}
	reused := c
	reused.Seq, reused.CommandID = v.Task.Model.Seq, "another-share"
	if _, _, err := e.DecideFindDisclosure(actor, reused, resolve, valid); !errors.Is(err, engine.ErrConflict) || calls != 1 {
		t.Fatal("a consumed token authorized a different proposal", err)
	}
	private := reused
	private.Scope, private.Token = "private", "new-search-ticket"
	v, text, err = e.DecideFindDisclosure(actor, private, func(context.Context, string) (string, error) { return "", nil }, valid)
	if err != nil || text != "" || posts.Load() != 3 || v.Status != "completed" {
		t.Fatalf("private receipt did not continue: %+v %q %v", v.Task, text, err)
	}

	path := "runs/" + c.RunID + "/events.jsonl"
	journal, err := root.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.SplitAfter(journal, []byte{'\n'})
	crashed := fresh(t)
	configureModel(t, crashed, srv.URL)
	if err := home.Dir(crashed, "runs/"+c.RunID); err != nil {
		t.Fatal(err)
	}
	if err := crashed.WriteFile(path, bytes.Join(lines[:decided], nil), 0600); err != nil {
		t.Fatal(err)
	}
	counts = [2]int32{posts.Load(), catalogs.Load()}
	e = reopen(t, crashed)
	v, text, err = e.DecideFindDisclosure(actor, c, resolve, nil)
	if err != nil || text != "" || calls != 1 || [2]int32{posts.Load(), catalogs.Load()} != counts ||
		v.Task.Phase != "model" || !slices.Equal(v.Task.ToolCalls, []agent.Observation{want}) {
		t.Fatalf("restart repeated work or lost the exact committed observation: %+v %q %v", v.Task, text, err)
	}

	// A private decision cannot be replayed with a shared observation even if
	// an otherwise consistent journal chain records it.
	if err := crashed.WriteFile(path, bytes.Join(lines[:decided-1], nil), 0600); err != nil {
		t.Fatal(err)
	}
	payload := bytes.Replace(v.Events[decided-1].Payload, []byte(`"decision":"share"`), []byte(`"decision":"private"`), 1)
	if _, err := store.Append(crashed, c.RunID, v.Events[:decided-1], "task.transition", jsontext.Value(payload)); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Open(crashed); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("replay accepted a shared observation as a private receipt: %v", err)
	}
}

func TestFindDisclosureDropsUncommittedSnapshot(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "")
	for _, scenario := range []string{"expired-token", "expired-before-commit", "private-result", "binding-changed", "cancelled", "stopped"} {
		t.Run(scenario, func(t *testing.T) {
			root := fresh(t)
			srv, posts, _ := nativeProvider(t, func(w http.ResponseWriter, turn int32, _ nativeRequest) {
				if turn != 1 {
					t.Error("uncommitted snapshot resumed the provider")
				}
				nativeCall(t, w, "file.1", "find_path", fileFindInput)
			})
			e, c := fileFindReview(t, root, srv.URL, 2)
			if scenario == "private-result" {
				c.Scope = "private"
			}
			const source = "package demo\nconst mustStayLocal = true\n"
			expired := errors.New("token expired")
			_, text, err := e.DecideFindDisclosure(actor, c, func(ctx context.Context, _ string) (string, error) {
				result := pathsearch.SharedPrefix + source
				switch scenario {
				case "expired-token":
					return result, expired
				case "binding-changed":
					if err := home.Atomic(root, "models.json", []byte(`{"accounts":{}}`)); err != nil {
						t.Error(err)
					}
				case "cancelled":
					v, err := e.Cancel(actor, c.RunID, engine.CancelRequest{TaskID: c.TaskID, CommandID: "cancel"})
					if err != nil || v.Status != "cancelled" || ctx.Err() == nil {
						t.Errorf("stop did not cancel the resolver: %s %v %v", v.Status, err, ctx.Err())
					}
				case "stopped":
					e.Stop()
				}
				return result, nil
			}, func() bool { return scenario != "expired-before-commit" })
			expected := map[string]error{
				"expired-token":         expired,
				"expired-before-commit": engine.ErrConflict,
				"private-result":        engine.ErrInvalid,
				"binding-changed":       policy.ErrDenied,
				"cancelled":             engine.ErrConflict,
				"stopped":               engine.ErrStopping,
			}[scenario]
			if !errors.Is(err, expected) || text != "" || posts.Load() != 1 {
				t.Fatalf("uncommitted snapshot escaped the decision: %q %v", text, err)
			}
			v := snapshot(t, reopen(t, root), c.RunID)
			if len(v.Task.ToolCalls) != 0 || scenario != "cancelled" && v.Task.Phase != "find" {
				t.Fatalf("restart consumed uncommitted review: %+v", v.Task)
			}
			for _, event := range v.Events {
				if agentKind(t, event) == "agent.find_decided" || bytes.Contains(event.Payload, []byte("mustStayLocal")) {
					t.Fatal("unapproved snapshot or consent reached the journal")
				}
			}
		})
	}
}
