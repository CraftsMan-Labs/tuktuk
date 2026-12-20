package builtin

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

func TestOMTSessionCheckpointAndScope(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "")
	root, err := home.Open(t.TempDir() + "/home")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var requests atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
		case "/v1/responses":
			io.WriteString(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Recorded answer"}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	if err := home.Atomic(root, "models.json", []byte(fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":%q,"models":["demo"]}}}`, provider.URL+"/v1"))); err != nil {
		t.Fatal(err)
	}
	e, err := engine.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { e.Stop(); e.Wait() }()
	accounts, err := model.List(t.Context(), root)
	if err != nil || len(accounts) != 1 || !model.ValidBinding(accounts[0].Binding) {
		t.Fatalf("model account unavailable: %v", err)
	}
	binding := accounts[0].Binding
	start := func(command, prompt string) engine.View {
		t.Helper()
		s, err := e.StartChat(policy.Operator, engine.ChatRequest{CommandID: command, Account: "lab", Model: "demo", Prompt: prompt})
		if err != nil || len(s.Tasks) != 1 || s.Tasks[0].Model == nil {
			t.Fatalf("checkpoint fixture could not pin: %v", err)
		}
		return s
	}
	s := start("completed", `["original question","original answer","follow-up question"]`)
	pending := start("pending", `["private incomplete question"]`)
	if v, err := e.Model(policy.Operator, s.ID, engine.ModelRequest{CommandID: "send", TaskID: s.ID, Seq: s.Tasks[0].Model.Seq, Binding: binding}); err != nil || v.Status != "completed" {
		t.Fatalf("checkpoint fixture did not complete: %s, %v", v.Status, err)
	}

	host := Host{Root: root, Engine: e}
	calls := requests.Load()
	invoke := func(plugin Plugin, req Request) Page {
		t.Helper()
		page, err := plugin.Open(t.Context(), host, req)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	if p := invoke(sessionsPlugin, Request{Op: "open"}); strings.Contains(p.Text, "follow-up question") || !strings.Contains(p.Text, omtSessionConfigFile) {
		t.Fatal("history escaped absent scope", p.Text)
	}
	if err := home.Atomic(root, omtSessionConfigFile, []byte(`{"accounts":{"lab":["demo"]}}`)); err != nil {
		t.Fatal(err)
	}
	p := invoke(sessionsPlugin, Request{Op: "search", Input: "ORIGINAL ANSWER"})
	if !strings.Contains(p.Text, s.ID) || strings.Contains(p.Text, pending.ID) || p.Checkpoint != nil || p.Context != "" {
		t.Fatalf("history leaked a partial attempt or populated draft: %s", p.Text)
	}
	inspect := invoke(sessionsPlugin, Request{Op: "locate", Input: s.ID})
	if !slices.ContainsFunc(inspect.Actions, func(a Action) bool { return a.Op == "resume" && a.Key == s.ID }) {
		t.Fatal("completed checkpoint cannot be resumed")
	}
	fork := invoke(sessionsPlugin, Request{Op: "fork", Key: s.ID + ":1"}).Checkpoint
	if fork == nil || !fork.Fork || fork.Binding != binding || !slices.Equal(fork.Messages, []string{"original question", "original answer"}) {
		t.Fatalf("unexpected fork: %+v", fork)
	}
	resume := invoke(sessionsPlugin, Request{Op: "resume", Key: s.ID}).Checkpoint
	if resume == nil || resume.Fork || !slices.Equal(resume.Messages, []string{"original question", "original answer", "follow-up question", "Recorded answer"}) {
		t.Fatalf("original history changed: %+v", resume)
	}
	handoff := invoke(contextPlugin, Request{Op: "handoff", Key: s.ID, Input: "Check the remaining case"})
	if handoff.Checkpoint == nil || handoff.Checkpoint.Binding != binding || handoff.Checkpoint.Model != "demo" ||
		len(handoff.Checkpoint.Messages) != 0 || !strings.Contains(handoff.Context, "Next task:\nCheck the remaining case") {
		t.Fatal("handoff lost its source destination or next task", handoff)
	}
	if err := root.Chmod(omtSessionConfigFile, 0644); err != nil {
		t.Fatal(err)
	}
	if p, err := contextPlugin.Open(t.Context(), host, Request{Op: "compact", Key: s.ID}); err == nil || p.Context != "" || p.Checkpoint != nil {
		t.Fatal("non-private scope permitted draft preparation", p)
	}
	if err := root.Remove(omtSessionConfigFile); err != nil {
		t.Fatal(err)
	}
	if p, err := sessionsPlugin.Open(t.Context(), host, Request{Op: "resume", Key: s.ID}); err == nil || p.Checkpoint != nil {
		t.Fatal("revoked scope still returned the checkpoint", p)
	}
	if requests.Load() != calls {
		t.Fatal("checkpoint preparation contacted the model provider")
	}
}

func TestOMTSessionTreeUsesExactBindingAndCompletedPrefix(t *testing.T) {
	checkpoint := func(id, binding string, history ...string) engine.Session {
		return engine.Session{SessionSummary: engine.SessionSummary{ID: id, Title: id, Account: "lab", Model: "demo", Turns: len(history) / 2}, Binding: strings.Repeat(binding, 64), Messages: history}
	}
	var text strings.Builder
	var page Page
	omtWriteSessionTree(&text, &page, []engine.Session{
		checkpoint("child", "a", "ask", "reply", "second", "answer"),
		checkpoint("parent", "a", "ask", "reply"),
		checkpoint("same-text-other-binding", "b", "ask", "reply", "second", "answer"),
		checkpoint("inferred-one", "a", "another", "common", "one", "answer"),
		checkpoint("inferred-two", "a", "another", "common", "two", "answer"),
	})
	tree := text.String()
	if !strings.Contains(tree, "\n- #parent ·") || !strings.Contains(tree, "\n  - #child ·") ||
		!strings.Contains(tree, "\n- #same-text-other-binding ·") || !strings.Contains(tree, "\n- Shared prefix: 1 completed turns\n  - #inferred-one ·") ||
		!strings.Contains(tree, "\n  - #inferred-two ·") {
		t.Fatal(tree)
	}
}

func TestOMTContextCompactsEscapedTextAndRejectsOversizeResume(t *testing.T) {
	s := engine.Session{
		SessionSummary: engine.SessionSummary{ID: "source", Account: "lab", Model: "demo", Turns: 2},
		Binding: strings.Repeat("a", 64),
		Messages: []string{"omit this old question", "omit this old answer", "recent question €", strings.Repeat("€\\\t\"\n", 3500)},
	}
	if _, err := omtSessionRestore(s, s.Turns, false); err == nil {
		t.Fatal("oversized checkpoint could enter a continuation draft")
	}
	page, err := omtPrepareContext(s, Request{Op: "compact", Input: "1024"}, omtContextDefaultBytes)
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(page.Context) || strings.Contains(page.Context, "omit this old") || !strings.Contains(page.Context, "recent question €") ||
		!strings.Contains(page.Context, "[excerpt]") || !strings.Contains(page.Text, "omits 1 earlier turn(s)") {
		t.Fatal("compaction lost provenance or Unicode boundaries", page.Text)
	}
	data, err := json.Marshal([]string{"Context:\n" + page.Context})
	if err != nil || len(data) > omtContextMinBytes || plan.ChatMessages(string(data)) == nil {
		t.Fatalf("compacted draft does not fit exact prompt budget: %d bytes, %v", len(data), err)
	}
}
