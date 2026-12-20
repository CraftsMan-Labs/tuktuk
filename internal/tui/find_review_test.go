package tui

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/model"
	"tuktuk/internal/pathsearch"
	"tuktuk/internal/plan"
)

func TestTerminalFileReviewSharesOnlyTheChosenFile(t *testing.T) {
	for _, tc := range []struct {
		name, mode   string
		share, empty bool
	}{
		{name: "ask share", mode: "ask", share: true},
		{name: "ask private after preview", mode: "ask"},
		{name: "selected shares without preview", mode: "selected", share: true},
		{name: "no eligible file", mode: "ask", empty: true},
		{name: "configured status only", mode: "private"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const question = "Can you tell me where gummy.py is and what it does?"
			const first, chosen = "/home/test/other/gummy.py", "/home/test/project/gummy.py"
			excerpt := pathsearch.SharedPrefix + "# private source\n" + strings.Repeat("print('bounded source')\n", 20)
			privateText, answer := first+"\n"+chosen, "The file prints bounded source."
			if !tc.share {
				answer = "Only the local search status was available."
			}
			if tc.empty {
				privateText = "No matching files were found."
			}
			files := []findFileChoice{{Path: first, Token: "first-token"}, {Path: chosen, Token: "chosen-token"}}
			if tc.empty {
				files = nil
			}
			call := agent.Observation{Tool: "find_path", Input: `{"kind":"any","name":"gummy.py"}`, CallID: "find-gummy"}
			m := &engine.ModelPreview{Account: "lab", Model: "demo", Binding: strings.Repeat("c", 64), Seq: 6,
				Prompt: encoded([]string{question}), Agent: &agent.Preview{Turn: 1, MaxTurns: 4, Tools: []string{"find_path"}, Find: &call}}
			v := nativeView("pending", "find", 6, m)
			a := console{ctx: t.Context(), width: 88, height: 15, plain: true}
			t.Cleanup(a.stopRequest)
			a.api = api{"http://127.0.0.1:1", "operator", func(r *http.Request, _ time.Duration) (*http.Response, error) {
				if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer operator" {
					t.Errorf("file operation was not a bearer-only POST: %s", r.URL.Path)
				}
				var body string
				switch r.URL.Path {
				case "/api/ui/find/review":
					var req findReviewRequest
					if err := json.UnmarshalRead(r.Body, &req, json.RejectUnknownMembers(true)); err != nil ||
						req.RunID != v.ID || req.TaskID != v.ID || req.Seq != m.Seq || tc.mode == "private" {
						t.Errorf("search did not use its pinned review: %+v (%v)", req, err)
					}
					if req.Scope == "home" && req.Token == "" {
						body = encoded(findScanReply{Text: privateText, Ticket: "search-ticket", Mode: tc.mode, Files: files})
					} else if req.Scope == "" && req.Token == "chosen-token" && tc.mode == "ask" && !tc.empty {
						body = encoded(findPreviewReply{Result: excerpt, Token: "preview-token"})
					} else {
						t.Errorf("wrong search scope or preview target: %+v", req)
					}
				case "/api/ui/find":
					var req engine.FindDecision
					if err := json.UnmarshalRead(r.Body, &req, json.RejectUnknownMembers(true)); err != nil ||
						req.RunID != v.ID || req.TaskID != v.ID || req.Seq != m.Seq || !plan.ValidID(req.CommandID) {
						t.Errorf("invalid file sharing decision: %+v (%v)", req, err)
					}
					wantScope, wantToken, text := "private", "search-ticket", ""
					obs := call
					obs.Result = agent.FindPrivate
					if tc.share {
						wantScope, wantToken, obs.Result = "share", "preview-token", excerpt
						if tc.mode == "selected" {
							wantToken = "chosen-token"
						}
					} else if tc.mode == "private" {
						wantScope, wantToken, text = "home", "", privateText
					}
					if req.Scope != wantScope || req.Token != wantToken {
						t.Errorf("wrong approval for exact file: %+v, want %s with %q", req, wantScope, wantToken)
					}
					done := nativeView("completed", "done", 12, nil)
					done.Tasks[0].Output, done.Tasks[0].ToolCalls = &answer, []agent.Observation{obs}
					body = `{"text":` + encoded(text) + `,"view":` + encoded(done) + `}`
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			}}
			a.openChat()
			a.showModels([]model.Account{{Account: m.Account, Models: []string{m.Model}, Binding: m.Binding, Mode: "local", Status: "ready", LocalFind: true,
				FileSharing: map[string]string{m.Model: tc.mode}}})
			a.handle(key{name: "enter"})
			a.chat.messages, a.chat.runID = []string{question}, v.ID
			a.finishChat(&v, 0)
			approve := func(command string) {
				a.handle(key{name: "end"})
				typeKeys(&a, command)
			}
			rows := func() string { return strings.Join(a.rows, "\n") }
			approve("home")
			receiveFindTest(t, &a)
			if tc.mode != "private" {
				if !a.findActive() || a.busy() || !slices.Equal(a.chat.messages, []string{question}) || strings.Contains(rows(), answer) {
					t.Fatal("scope approval advanced the model without a file decision", rows())
				}
				if tc.empty {
					if !strings.Contains(rows(), "No eligible file to share.") {
						t.Fatal("missing no-match exit", rows())
					}
				} else if !strings.Contains(rows(), first) || !strings.Contains(rows(), chosen) {
					t.Fatal("exact matches were not available to disambiguate", rows())
				}
				if tc.mode == "ask" && !tc.empty {
					approve("preview 2")
					receiveFindTest(t, &a)
					for _, want := range []string{chosen, "lab / demo", "will be recorded in the journal", "# private source"} {
						if !strings.Contains(rows(), want) {
							t.Fatalf("preview omitted %q: %s", want, rows())
						}
					}
					if strings.Contains(rows(), first) || !slices.Equal(a.chat.messages, []string{question}) {
						t.Fatal("preview included the wrong match or advanced the model")
					}
					a.handle(key{name: "home"})
					typeKeys(&a, "share")
					if a.busy() {
						t.Fatal("shared before reaching the end of the preview")
					}
					a.handle(key{name: "end"})
					a.handle(key{name: "paste", text: "share"})
					a.handle(key{name: "enter"})
					if a.busy() {
						t.Fatal("paste approved sharing")
					}
					if tc.share {
						a.handle(key{name: "esc"})
						if a.busy() || strings.Contains(rows(), "# private source") || !strings.Contains(rows(), first) {
							t.Fatal("Esc retained unapproved text or left file selection", rows())
						}
						a.handle(key{name: "\x12"})
						a.handle(key{name: "end"})
						a.handle(key{name: "enter"})
						if a.busy() || strings.Contains(rows(), first) {
							t.Fatal("retry reused a scope or old search results", rows())
						}
						approve("home")
						receiveFindTest(t, &a)
						approve("preview 2")
						receiveFindTest(t, &a)
					}
				}
				switch {
				case tc.share && tc.mode == "selected":
					approve("share 2")
				case tc.share:
					approve("share")
				default:
					approve("private")
				}
				receiveFindTest(t, &a)
			}
			text := rows()
			if a.findActive() || !slices.Equal(a.chat.messages, []string{question, answer}) || strings.Contains(text, "# private source") ||
				!strings.Contains(text, privateText) && (!strings.Contains(text, first) || !strings.Contains(text, chosen)) {
				t.Fatal("completed conversation lost private paths, kept preview text, or changed the chat", text)
			}
			if tc.share && (!strings.Contains(text, "File excerpt recorded for sharing") || !strings.Contains(text, `Approved file (path shown only here): "`+chosen+`"`)) {
				t.Fatal("missing exact evidence of the disclosure", text)
			}
			if !tc.share && (!strings.Contains(text, "private results not saved") || strings.Contains(text, "File excerpt recorded for sharing")) {
				t.Fatal("private lookup shown as shared", text)
			}
		})
	}
}
