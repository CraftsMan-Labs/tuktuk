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
	"tuktuk/internal/plan"
	"tuktuk/internal/workspace"
)

func nativeView(status, phase string, seq int, m *engine.ModelPreview) engine.View {
	return engine.View{
		Summary: engine.Summary{ID: "native", PlanID: "chat", Status: status}, LastSeq: seq,
		Tasks: []engine.Task{{ID: "native", Checkpoint: engine.Checkpoint{Phase: phase}, Model: m}},
	}
}

func TestNativeChatConsentLiveToolsAndSequentialFind(t *testing.T) {
	const question = "Find a folder named gummy on this computer"
	const answer = "/find folder gummy"
	const private = "/private/**local**/gummy\x1b]52;not-a-command"
	prompt := encoded([]string{question})
	account := model.Account{
		Account: "lab", Mode: "local", Status: "ready", Binding: strings.Repeat("a", 64),
		Models: []string{"demo", "plain"}, LocalFind: true, URL: "http://127.0.0.1:1234/v1",
		Workspaces: map[string]workspace.Grant{"demo": {
			ID: "staged", Files: []string{"cmd/main.go", "README.md"}, Tools: []string{"search", "edit_file", "find", "read_file", "edit", "write"},
		}},
	}
	tools := []string{"calculate", "text_stats", "find_path", "search", "find", "read_file"}
	calc := agent.Observation{Tool: "calculate", Input: "6*7", Result: "42", CallID: "calc"}
	first := agent.Observation{Tool: "find_path", Input: `{"kind":"folder","name":"gummy"}`, CallID: "first"}
	second := agent.Observation{Tool: "find_path", Input: `{"kind":"file","name":"second.txt"}`, CallID: "second"}
	found, rejected := first, second
	found.Result, rejected.Result = agent.FindPrivate, agent.FindDeclined
	preview := &engine.ModelPreview{Account: "lab", Model: "demo", Prompt: prompt, Seq: 2,
		Agent: &agent.Preview{Turn: 1, MaxTurns: 4, Tools: tools}}
	findView := func(seq, turn int, pending agent.Observation, calls ...agent.Observation) engine.View {
		m, p := *preview, *preview.Agent
		m.Binding, m.Seq, m.Agent = account.Binding, seq, &p
		p.Turn, p.History, p.Find, p.Workspace = turn, calls, &pending, "staged"
		v := nativeView("pending", "find", seq, &m)
		v.Tasks[0].ToolCalls = calls
		return v
	}
	completed := nativeView("completed", "done", 16, nil)
	output := answer
	completed.Tasks[0].Output = &output
	completed.Tasks[0].ToolCalls = []agent.Observation{calc, found, rejected}

	a := console{ctx: t.Context(), width: 82, height: 24, plain: true}
	t.Cleanup(a.stopRequest)
	var previousDecision string
	a.api = api{"http://127.0.0.1:1", "operator", func(r *http.Request, _ time.Duration) (*http.Response, error) {
		body := ""
		h := http.Header{"Content-Type": {"application/json"}}
		switch r.URL.Path {
		case "/api/v1/chat":
			var req engine.ChatRequest
			if err := json.UnmarshalRead(r.Body, &req, json.RejectUnknownMembers(true)); err != nil || req.Account != "lab" || req.Model != "demo" || req.Prompt != prompt || req.MaxTurns != 4 || !slices.Equal(req.Tools, tools) {
				t.Errorf("wrong chat pin: %+v (%v)", req, err)
			}
			body = encoded(nativeView("pending", "model", 2, preview))
		case "/api/v1/runs/native/model":
			var req engine.ModelRequest
			if err := json.UnmarshalRead(r.Body, &req); err != nil || req.TaskID != "native" || req.Seq != 2 || req.Binding != account.Binding || req.MaxTurns != 4 || req.Workspace != "staged" || !plan.ValidID(req.CommandID) {
				t.Errorf("wrong model consent: %+v (%v)", req, err)
			}
			h.Set("Content-Type", "application/x-ndjson")
			body = `{"delta":"provisional text"}` + "\n" + `{"tool":` + encoded(calc) + "}\n" +
				`{"view":` + encoded(findView(7, 2, first, calc)) + "}\n"
		case "/api/ui/find":
			var req engine.FindDecision
			if err := json.UnmarshalRead(r.Body, &req, json.RejectUnknownMembers(true)); err != nil || r.Header.Get("Authorization") != "Bearer operator" ||
				req.RunID != "native" || req.TaskID != "native" || !plan.ValidID(req.CommandID) || req.CommandID == previousDecision {
				t.Errorf("incorrect bound decision: %+v (%v)", req, err)
			}
			if previousDecision == "" && req.Seq == 7 && req.Scope == "home" {
				body = `{"text":` + encoded(private) + `,"view":` + encoded(findView(11, 3, second, calc, found)) + `}`
			} else if previousDecision != "" && req.Seq == 11 && req.Scope == "reject" {
				body = `{"text":"","view":` + encoded(completed) + `}`
			} else {
				t.Errorf("search used the wrong sequence/scope: %+v", req)
			}
			previousDecision = req.CommandID
		default:
			t.Errorf("unexpected request %s", r.URL.RequestURI())
		}
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
	}}
	a.openChat()
	a.showModels([]model.Account{account})
	a.handle(key{name: "enter"})
	if frame := strings.Join(a.frame(), "\n"); !strings.Contains(frame, "Tools / up to 4 model requests / Ctrl-G") ||
		!strings.Contains(frame, "Enter reviews chat history") || a.busy() {
		t.Fatal("model selection did not default to review with tools", frame)
	}
	a.handle(key{name: "\x07"})
	if frame := strings.Join(a.frame(), "\n"); !strings.Contains(frame, "Enter sends chat history") || strings.Contains(frame, "Enter reviews chat history") {
		t.Fatal("text-only toggle did not update the header", frame)
	}
	a.handle(key{name: "\x07"})
	typeKeys(&a, question)
	if a.layer != "chat-consent" || a.busy() || len(a.chat.messages) != 0 {
		t.Fatal("submitted without inspecting native consent")
	}
	previewText := strings.Join(a.rows, "\n")
	for _, text := range []string{"Local inference", "up to 4 model requests", "calculate, text_stats, find_path", "cmd/main.go", "README.md", question} {
		if !strings.Contains(previewText, text) {
			t.Fatalf("consent omitted %q: %s", text, previewText)
		}
	}
	if strings.Contains(previewText, "edit") || strings.Contains(previewText, "write") {
		t.Fatal("a write tool entered chat consent")
	}
	a.handle(key{name: "end"})
	a.handle(key{name: "paste", text: "authorize"})
	a.handle(key{name: "enter"})
	if a.busy() {
		t.Fatal("paste authorized inference")
	}
	a.handle(key{name: "esc"})
	if a.chat.draft != question || a.busy() {
		t.Fatal("leaving review changed the draft")
	}
	a.handle(key{name: "enter"})
	a.handle(key{name: "end"})
	typeKeys(&a, "authorize")
	receiveFindTest(t, &a) // Verify the pinned preview and start inference.
	receiveFindTest(t, &a) // Provisional text, not yet committed.
	if !strings.Contains(strings.Join(a.rows, "\n"), "provisional text") {
		t.Fatal("missing provisional stream")
	}
	receiveFindTest(t, &a) // Native tool replaces its provisional text.
	if rows := strings.Join(a.rows, "\n"); !strings.Contains(rows, "Tool · calculate") || strings.Contains(rows, "provisional text") || !a.busy() {
		t.Fatal("live tool did not replace prior provisional text", rows)
	}
	receiveFindTest(t, &a)
	if rows := strings.Join(a.rows, "\n"); strings.Count(rows, "Tool · calculate") != 1 || !strings.Contains(rows, "Review 7") || !a.findActive() {
		t.Fatal("committed tool not reconciled with its stream event or search not bound", rows)
	}
	a.handle(key{name: "end"})
	typeKeys(&a, "home")
	receiveFindTest(t, &a)
	if a.chat.latestFind().target.Name != "second.txt" || len(a.chat.messages) != 1 {
		t.Fatal("continuation did not pause at the next call")
	}
	a.handle(key{name: "esc"}) // The second call is rejected, not abandoned.
	receiveFindTest(t, &a)
	rows := strings.Join(a.rows, "\n")
	if a.findActive() || !slices.Equal(a.chat.messages, []string{question, answer}) || strings.ContainsRune(rows, '\x1b') ||
		!strings.Contains(rows, `/private/**local**/gummy\x1b]52;not-a-command`) || !strings.Contains(rows, "Local search · Declined") ||
		strings.Count(rows, "Local search") != 2 || strings.Contains(rows, "Tool · find_path") || strings.Contains(rows, "guess matches") ||
		strings.Index(rows, "Tool · calculate") >= strings.Index(rows, "Assistant\n") {
		t.Fatal("private output or committed rows were unsafe, out of order, or sent to chat history", rows)
	}
	a.openModels()
	a.handle(key{name: "down"})
	a.handle(key{name: "enter"})
	if !a.chat.toolsEnabled() || len(a.chat.messages) != 0 || strings.Contains(strings.Join(a.rows, "\n"), "local**/") {
		t.Fatal("model switch did not default to tools or clear old tool data")
	}
}

func TestNativeChatRefusesSubstitutedPreview(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*engine.ModelPreview)
	}{
		{"prompt", func(m *engine.ModelPreview) { m.Prompt += " " }},
		{"turn", func(m *engine.ModelPreview) { m.Agent.Turn++ }},
		{"budget", func(m *engine.ModelPreview) { m.Agent.MaxTurns++ }},
		{"tool order", func(m *engine.ModelPreview) { m.Agent.Tools = []string{"text_stats", "calculate"} }},
		{"unexpected tool", func(m *engine.ModelPreview) { m.Agent.Tools = append(m.Agent.Tools, "find_path") }},
		{"prior calls", func(m *engine.ModelPreview) { m.Agent.History = []agent.Observation{{Tool: "calculate"}} }},
		{"prior grant", func(m *engine.ModelPreview) { m.Agent.Workspace = "unseen" }},
		{"prior binding", func(m *engine.ModelPreview) { m.Binding = strings.Repeat("a", 64) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := console{ctx: t.Context(), width: 80, height: 24, plain: true}
			t.Cleanup(a.stopRequest)
			a.chat.target = destination{account: "lab", name: "demo", binding: strings.Repeat("a", 64), mode: "local"}
			a.api = api{"http://127.0.0.1:1", "operator", func(r *http.Request, _ time.Duration) (*http.Response, error) {
				var req engine.ChatRequest
				if r.URL.Path != "/api/v1/chat" || json.UnmarshalRead(r.Body, &req) != nil || !slices.Equal(req.Tools, []string{"calculate", "text_stats"}) {
					t.Errorf("locked profile advertised private find or granted a substituted preview: %s %+v", r.URL.Path, req)
				}
				m := &engine.ModelPreview{Seq: 2, Account: req.Account, Model: req.Model, Prompt: req.Prompt,
					Agent: &agent.Preview{Turn: 1, MaxTurns: req.MaxTurns, Tools: req.Tools}}
				tc.change(m)
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(encoded(nativeView("pending", "model", 2, m))))}, nil
			}}
			a.openChat()
			typeKeys(&a, "Question")
			a.handle(key{name: "end"})
			typeKeys(&a, "authorize")
			receiveFindTest(t, &a)
			if a.busy() || len(a.chat.messages) != 0 || !strings.Contains(a.notice, "Preview mismatch") {
				t.Fatal("terminal authorized an incorrect preview")
			}
		})
	}
}

func TestNativeChatStreamOutputLimitResetsAtCommittedTool(t *testing.T) {
	delta := strings.Repeat("x", model.MaxOutputBytes/2+1)
	tool := agent.Observation{Tool: "calculate", Input: "6*7", Result: "42", CallID: "tool"}
	v := nativeView("completed", "done", 6, nil)
	body := `{"delta":` + encoded(delta) + "}\n" + `{"tool":` + encoded(tool) + "}\n" +
		`{"delta":` + encoded(delta) + "}\n" + `{"view":` + encoded(v) + "}\n"
	s := api{"http://127.0.0.1:1", "operator", func(_ *http.Request, _ time.Duration) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200, Header: http.Header{"Content-Type": {"application/x-ndjson"}}, Body: io.NopCloser(strings.NewReader(body)),
		}, nil
	}}
	out := make(chan update, 4)
	if _, err := s.chatResponse(t.Context(), query{command: &action{path: "runs/native/model", body: []byte("{}")}}, out); err != nil {
		t.Fatal("combined text limit rejected individually bounded turns", err)
	}
	if len(out) != 3 {
		t.Fatal("stream did not publish the next turn's bounded text after its tool")
	}
	first, observation, second := <-out, <-out, <-out
	if first.partial != delta || observation.toolCall == nil || observation.toolCall.CallID != tool.CallID || second.partial != delta {
		t.Fatal("provisional text crossed a committed tool boundary")
	}
}

func TestTerminalRecoversBrowserFindAndCancelsPrivateReviewScan(t *testing.T) {
	m := &engine.ModelPreview{
		Account: "browser", Model: "demo", Binding: strings.Repeat("a", 64), Seq: 5, Prompt: `["Request from browser"]`,
		Agent: &agent.Preview{Turn: 1, MaxTurns: 4, Tools: []string{"find_path"},
			Find: &agent.Observation{Tool: "find_path", Input: `{"kind":"file","name":"private"}`, CallID: "browser-call"}},
	}
	a := inspectTask(t, nativeView("pending", "find", 5, m).Tasks[0])
	a.view = nativeView("pending", "find", 5, m)
	a.rebuild()
	scanning := make(chan struct{})
	a.api = api{"http://127.0.0.1:1", "operator", func(r *http.Request, _ time.Duration) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/v1/models":
			account := model.Account{
				Account: m.Account, Binding: m.Binding, Models: []string{m.Model}, Status: "ready",
				LocalFind: true, Mode: "local", FileSharing: map[string]string{m.Model: "ask"},
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(encoded([]model.Account{account})))}, nil
		case "/api/ui/find/review":
			var req findReviewRequest
			if err := json.UnmarshalRead(r.Body, &req, json.RejectUnknownMembers(true)); err != nil ||
				req.RunID != "native" || req.TaskID != "native" || req.Seq != 5 || req.Scope != "machine" || req.Token != "" {
				t.Errorf("recovery did not scan the pinned browser proposal: %+v (%v)", req, err)
			}
			close(scanning)
			<-r.Context().Done()
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"text":"stale-private-result"}`))}, nil
		case "/api/v1/runs/native/cancel":
			var req engine.CancelRequest
			if err := json.UnmarshalRead(r.Body, &req); err != nil || req.TaskID != "native" || !plan.ValidID(req.CommandID) {
				t.Errorf("wrong cancel command: %+v (%v)", req, err)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(encoded(nativeView("cancelled", "done", 8, nil))))}, nil
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			return &http.Response{StatusCode: 404, Body: http.NoBody}, nil
		}
	}}
	if !strings.Contains(strings.Join(a.frame(), "\n"), "f review search") {
		t.Fatal("run inspector did not expose search review")
	}
	a.handle(key{name: "f"})
	receiveFindTest(t, a)
	if a.screen != "chat" || !a.findActive() || a.busy() || a.chat.latestFind().bound.callID != "browser-call" {
		t.Fatal("opened neither a pinned inline review nor a safe idle chat")
	}
	a.handle(key{name: "end"})
	typeKeys(a, "machine")
	select {
	case <-scanning:
	case <-time.After(time.Second):
		t.Fatal("approved scan did not start")
	}
	stale := a.results
	a.handle(key{name: "esc"})
	receiveFindTest(t, a)
	select {
	case <-stale:
	case <-time.After(time.Second):
		t.Fatal("cancel did not close the original request")
	}
	if a.busy() || a.findActive() || a.notice != "Run canceled" || len(a.chat.messages) != 0 || strings.Contains(strings.Join(a.rows, "\n"), "stale-private-result") {
		t.Fatal("durable cancel left an active review, leaked the private result or kept a failed prompt")
	}
}
