package engine_test

import (
	"bytes"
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
)

const codingPlan = `{"version":1,"id":"draft","start":"ask","steps":[
 {"id":"ask","type":"agent","account":"lab","model":"demo","prompt":"Fix main.go","tools":["read_file","edit_file"],"maxTurns":3,"next":"done"},
 {"id":"done","type":"end"}]}`

func TestWorkspaceDecisionsAndRecovery(t *testing.T) {
	for _, tc := range []struct{ tool, input, old, receipt string }{
		{"edit_file", `{"path":"main.go","old":"31","new":"32"}`, "31", "edit applied"},
		{"edit", `{"path":"main.go","edits":[{"oldText":"31","newText":"32"}]}`, "31", "edit applied"},
		{"write", `{"path":"main.go","content":"package app\nconst n = 32\n"}`, "package app\nconst n = 31\n", "write applied"},
	} {
		for _, scenario := range []string{"approve", "reject", "revise", "forged-feedback", "changed", "revoked", "inspection", "cancel"} {
			t.Run(tc.tool+"/"+scenario, func(t *testing.T) {
				t.Setenv("TUKTUK_PROFILE", "restricted")
				root := fresh(t)
				const path = "workspaces/app/main.go"
				const original = "package app\nconst n = 31\n"
				if err := home.Dir(root, "workspaces/app"); err != nil {
					t.Fatal(err)
				}
				write := func(name, data string) {
					t.Helper()
					if err := home.Atomic(root, name, []byte(data)); err != nil {
						t.Fatal(err)
					}
				}
				checkFile := func(want string) {
					t.Helper()
					if data, err := root.ReadFile(path); err != nil || string(data) != want {
						t.Fatalf("file %q, want %q: %v", data, want, err)
					}
				}
				write(path, original)
				var posts atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.URL.Path == "/v1/models" {
						io.WriteString(w, `{"data":[{"id":"demo"}]}`)
						return
					}
					body, _ := io.ReadAll(req.Body)
					switch posts.Add(1) {
					case 1:
						agentResponse(t, w, `{"tool":"read_file","input":"main.go"}`)
					case 2:
						if !bytes.Contains(body, []byte("const n = 31")) {
							t.Error("missing file observation")
						}
						agentResponse(t, w, fmt.Sprintf(`{"tool":%q,"input":%q}`, tc.tool, tc.input))
					case 3:
						if scenario == "revise" {
							if !bytes.Contains(body, []byte("not applied")) || !bytes.Contains(body, []byte("explain instead")) {
								t.Error("returned edit missing from next turn")
							}
							agentResponse(t, w, `{"final":"left unchanged"}`)
							return
						}
						if !bytes.Contains(body, []byte(tc.receipt)) {
							t.Error("missing edit receipt")
						}
						agentResponse(t, w, `{"final":"fixed"}`)
					default:
						t.Error("unexpected inference")
					}
				}))
				defer srv.Close()
				pattern := "blocked"
				if scenario == "inspection" {
					pattern = "const n = 31"
				}
				config := fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":"%s/v1","models":["demo"],"pii_patterns":[%q],"workspaces":{"demo":{"id":"app","files":["main.go"],"tools":["read_file",%q]}}}}}`, srv.URL, pattern, tc.tool)
				write("models.json", config)
				e, start := startAgent(t, root, strings.Replace(codingPlan, "edit_file", tc.tool, 1))
				cmd := engine.ModelRequest{TaskID: start.ID, Seq: start.Task.Model.Seq, CommandID: "consent", Binding: modelBinding(t, root), MaxTurns: 3}
				if _, err := e.Model(actor, start.ID, cmd); !errors.Is(err, engine.ErrConflict) || posts.Load() != 0 {
					t.Fatal("old client consented to a workspace", err)
				}
				cmd.Workspace = "app"
				v, err := e.Model(actor, start.ID, cmd)
				if err != nil {
					t.Fatal(err)
				}
				checkFile(original)
				if scenario == "inspection" {
					if posts.Load() != 1 || v.Status != "failed" || !bytes.Contains(v.Events[len(v.Events)-1].Payload, []byte("inspection_blocked")) {
						t.Fatal("inspection did not stop file disclosure", v.Status, posts.Load())
					}
					return
				}
				if v.Status != "pending" || v.Task.Phase != "workspace" || v.Task.Model.Agent.Proposal.Old != tc.old || v.Task.Model.Agent.Proposal.WholeFile != (tc.tool == "write") || posts.Load() != 2 {
					t.Fatal("missing edit checkpoint", v.Task, posts.Load())
				}
				d := engine.WorkspaceDecision{TaskID: start.ID, Seq: v.Task.Model.Seq, CommandID: "review", Decision: "approve"}
				if _, err := e.DecideWorkspace("not-operator", start.ID, d); err == nil {
					t.Fatal("unauthorized decision")
				}
				stale := d
				stale.Seq--
				if _, err := e.DecideWorkspace(actor, start.ID, stale); !errors.Is(err, engine.ErrConflict) {
					t.Fatal("stale decision", err)
				}
				wantStatus, wantFile, wantPosts := "failed", original, int32(2)
				switch scenario {
				case "forged-feedback":
					for i, event := range v.Events {
						if agentKind(t, event) == "agent.observed" {
							forged := event.Payload
							forged = bytes.Replace(forged, []byte(`"}}`), []byte(`","feedback":"injected"}}`), 1)
							rejectForgedTransition(t, root, v, i, forged)
							return
						}
					}
					t.Fatal("no recorded read")
				case "revise":
					review := engine.AgentReview{TaskID: start.ID, Seq: d.Seq, CommandID: "revise", Decision: "accept"}
					if _, err := e.ReviewAgent(actor, start.ID, review); !errors.Is(err, engine.ErrConflict) {
						t.Fatal("answer review bypassed workspace approval", err)
					}
					review.Decision, review.Feedback = "revise", "explain instead"
					v, err = e.ReviewAgent(actor, start.ID, review)
					if err != nil || v.Task.Phase != "model" || v.Task.Model.Agent.Proposal != nil || posts.Load() != 2 {
						t.Fatal("revision did not stop for consent", v.Task, err)
					}
					checkFile(original)
					e = reopen(t, root)
					if _, err := e.DecideWorkspace(actor, start.ID, d); !errors.Is(err, engine.ErrConflict) {
						t.Fatal("stale approval survived revision", err)
					}
					cmd.Seq, cmd.CommandID, cmd.Workspace = v.Task.Model.Seq, "resume", "other"
					if _, err := e.Model(actor, start.ID, cmd); !errors.Is(err, engine.ErrConflict) {
						t.Fatal("revision switched workspace", err)
					}
					cmd.Workspace = "app"
					v, err = e.Model(actor, start.ID, cmd)
					if err != nil || v.Status != "completed" || posts.Load() != 3 {
						t.Fatal("could not resume after returning edit", v.Task, err)
					}
					checkFile(original)
					return
				case "approve":
					wantStatus, wantFile, wantPosts = "completed", strings.Replace(original, "31", "32", 1), 3
				case "reject":
					d.Decision, wantStatus = "reject", "rejected"
				case "revoked":
					write("models.json", `{"accounts":{}}`)
				case "changed":
					wantFile += "// concurrent change\n"
					write(path, wantFile)
				case "cancel":
					if _, err := e.Cancel(actor, start.ID, engine.CancelRequest{TaskID: start.ID, CommandID: "stop"}); err != nil {
						t.Fatal(err)
					}
					if _, err := reopen(t, root).DecideWorkspace(actor, start.ID, d); !errors.Is(err, engine.ErrConflict) {
						t.Fatal("accepted canceled action", err)
					}
					checkFile(original)
					return
				}
				for range 2 {
					e = reopen(t, root)
					v, err = e.DecideWorkspace(actor, start.ID, d)
					if err != nil || v.Status != wantStatus || posts.Load() != wantPosts {
						t.Fatalf("got %s, %d calls: %v; want %s, %d", v.Status, posts.Load(), err, wantStatus, wantPosts)
					}
					checkFile(wantFile)
					if scenario == "changed" && !bytes.Contains(v.Events[len(v.Events)-1].Payload, []byte("workspace_stale")) {
						t.Fatal("a known digest mismatch must not be reported as an uncertain action")
					}
				}
				if scenario != "approve" {
					return
				}
				d.Decision = "reject"
				if _, err := e.DecideWorkspace(actor, start.ID, d); !errors.Is(err, engine.ErrConflict) {
					t.Fatal("changed decision with duplicate ID", err)
				}
				// Simulate a crash just after approval. Even if the file again has the
				// reviewed digest, the action may have run and cannot be retried.
				journal := "runs/" + v.ID + "/events.jsonl"
				data, err := root.ReadFile(journal)
				if err != nil {
					t.Fatal(err)
				}
				write(path, original)
				write(journal, string(bytes.Join(bytes.SplitAfter(data, []byte{'\n'})[:d.Seq+1], nil)))
				for range 2 {
					v = snapshot(t, reopen(t, root), start.ID)
					if v.Status != "failed" || !bytes.Contains(v.Events[len(v.Events)-1].Payload, []byte("workspace_unconfirmed")) || posts.Load() != 3 {
						t.Fatal("lost approval uncertainty", v.Status, posts.Load())
					}
					checkFile(original)
				}
			})
		}
	}
}
