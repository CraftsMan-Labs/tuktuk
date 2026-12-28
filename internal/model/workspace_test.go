package model

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/agent"
	"tuktuk/internal/workspace"
)

func TestWorkspaceConfigRequiresExactLocalModel(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	for _, tc := range []struct {
		name, mode, url, key, model, path string
	}{
		{"model key", "local", "http://127.0.0.1:1/v1", "", "Demo", "main.go"},
		{"file path", "local", "http://127.0.0.1:1/v1", "", "demo", "../main.go"},
		{"API provider", "api", "", "synthetic-key", "demo", "main.go"},
		{"ChatGPT provider", "chatgpt", "", "", "demo", "main.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := testRoot(t)
			writeConfig(t, root, config{Profile: "connected", Accounts: map[string]grant{
				"lab": {Mode: tc.mode, URL: tc.url, Key: tc.key, Models: []string{"demo"}, Workspaces: map[string]workspace.Grant{
					tc.model: {ID: "staged", Files: []string{tc.path}, Tools: []string{"read_file"}},
				}},
			}})
			if _, err := load(root); !errors.Is(err, ErrConfig) {
				t.Fatalf("invalid workspace configuration: %v", err)
			}
		})
	}
}

func TestWorkspaceReviewAndRevocationBeforeDiscovery(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "restricted")
	var gets, posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/models":
			gets.Add(1)
			io.WriteString(w, localCatalog)
		case "POST /v1/responses":
			posts.Add(1)
			io.WriteString(w, localTurn)
		default:
			t.Error("unexpected request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	root := testRoot(t)
	w := workspace.Grant{ID: "staged", Files: []string{"main.go"}, Tools: []string{"read_file", "search"}}
	g := grant{Mode: "local", URL: server.URL + "/v1", Models: []string{"demo"}, Inspection: inspectionPolicy{regexp.MustCompile(`^blocked$`)}, Workspaces: map[string]workspace.Grant{"demo": w}}
	c := config{Accounts: map[string]grant{"lab": g}}
	writeConfig(t, root, c)
	ctx := t.Context()
	accounts, err := List(ctx, root)
	if err != nil || len(accounts) != 1 || accounts[0].Workspaces["demo"].ID != w.ID {
		t.Fatalf("discovery: %+v, %v", accounts, err)
	}
	binding := accounts[0].Binding
	tools := []string{"read_file", "calculate"}
	if current, err := Workspace(ctx, root, "lab", "demo", binding, tools); err != nil || !slices.Equal(current.Files, w.Files) {
		t.Fatalf("workspace lookup: %+v, %v", current, err)
	}
	infer := func(id string, history []agent.Observation) (string, error) {
		const goal = "Find the definition."
		prompt := agent.CurrentProtocol.TurnPrompt(goal, tools, history, len(history)+1, 3)
		out, err := Infer(ctx, root, TextRequest{Account: "lab", Model: "demo", Prompt: prompt, Binding: binding,
			Agent: &AgentContext{Goal: goal, History: history, Tools: tools, Workspace: id}})
		return out.Text, err
	}
	for _, id := range []string{"", "not-reviewed"} {
		if _, err := infer(id, nil); !errors.Is(err, ErrBinding) {
			t.Fatalf("unreviewed workspace %q: %v", id, err)
		}
	}
	if gets.Load() != 2 || posts.Load() != 0 {
		t.Fatal("unreviewed workspace contacted provider")
	}
	if out, err := infer(w.ID, nil); err != nil || out != " local greeting\n" {
		t.Fatalf("authorized turn: %q, %v", out, err)
	}
	w.Tools = []string{"search"}
	g.Workspaces["demo"] = w
	writeConfig(t, root, c)
	history := []agent.Observation{{Tool: "read_file", Input: "main.go", Result: "retained private source"}}
	if _, err := Workspace(ctx, root, "lab", "demo", binding, tools); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("revoked workspace tool access: %v", err)
	}
	if _, err := infer(w.ID, history); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("revoked workspace tool inference: %v", err)
	}
	delete(g.Workspaces, "demo")
	writeConfig(t, root, c)
	if _, err := Workspace(ctx, root, "lab", "demo", binding, tools); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("revoked workspace lookup: %v", err)
	}
	if gets.Load() != 3 || posts.Load() != 1 {
		t.Fatal("revoked workspace contacted provider")
	}
}

func TestAgentRejectsWorkspaceHistoryWithoutToolApproval(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root := testRoot(t)
	writeConfig(t, root, config{Profile: "connected", Accounts: map[string]grant{
		"cloud": {Mode: "api", Key: "synthetic-key", Models: []string{"demo"}},
		"lab": {Mode: "local", URL: "http://127.0.0.1:1/v1", Models: []string{"demo"}, Workspaces: map[string]workspace.Grant{
			"demo": {ID: "staged", Files: []string{"main.go"}, Tools: []string{"edit_file", "read_file"}},
		}},
	}})
	s := service{transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("unapproved workspace history contacted a provider")
		return nil, nil
	})}
	for _, tc := range []struct {
		account, id string
		tools       []string
	}{
		{account: "cloud"},
		{account: "cloud", tools: []string{"calculate"}},
		{account: "lab", id: "staged", tools: []string{"read_file"}},
	} {
		const goal = "Find the definition."
		history := []agent.Observation{{Tool: "edit_file", Input: `{"path":"main.go","old":"before","new":"after"}`, Result: "applied"}}
		prompt := agent.CurrentProtocol.TurnPrompt(goal, tc.tools, history, 2, 3)
		req := TextRequest{Account: tc.account, Model: "demo", Prompt: prompt, Binding: strings.Repeat("a", 64),
			Agent: &AgentContext{Goal: goal, History: history, Tools: tc.tools, Workspace: tc.id}}
		if _, err := s.infer(t.Context(), root, req); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("unapproved history for %s with tools %v: %v", tc.account, tc.tools, err)
		}
	}
}

func TestWorkspaceBindingIsCanonicalAndRechecked(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root := testRoot(t)
	w := workspace.Grant{ID: "staged", Files: []string{"main.go", "main_test.go"}, Tools: []string{"read_file", "run_check"}, Check: &workspace.Check{
		Path: "/opt/checker", Args: []string{"first", "second"}, SHA256: strings.Repeat("a", 64),
	}}
	g := grant{Mode: "local", URL: "http://127.0.0.1:1/v1", Models: []string{"demo"}, Workspaces: map[string]workspace.Grant{"demo": w}}
	c := config{Accounts: map[string]grant{"lab": g}}
	writeConfig(t, root, c)
	var changeOnGet func()
	s := service{transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet {
			t.Fatal("stale workspace binding dispatched inference")
		}
		if changeOnGet != nil {
			changeOnGet()
		}
		return wireResponse(http.StatusOK, localCatalog)
	})}
	ctx := t.Context()
	binding := func() string {
		t.Helper()
		accounts, err := s.list(ctx, root)
		if err != nil || len(accounts) != 1 || accounts[0].Status != "ready" {
			t.Fatalf("discovery: %+v, %v", accounts, err)
		}
		return accounts[0].Binding
	}
	original := binding()
	slices.Reverse(w.Files)
	slices.Reverse(w.Tools)
	writeConfig(t, root, c)
	if got := binding(); got != original {
		t.Fatal("reordering workspace file and tool sets changed the binding")
	}
	changeOnGet = func() {
		slices.Reverse(w.Check.Args)
		writeConfig(t, root, c)
	}
	req := TextRequest{Account: "lab", Model: "demo", Prompt: "review workspace", Binding: original,
		Agent: &AgentContext{Goal: "review workspace", Tools: []string{"read_file"}, Workspace: w.ID}}
	if _, err := s.infer(ctx, root, req); !errors.Is(err, ErrBinding) {
		t.Fatalf("workspace changed during discovery: %v", err)
	}
	changeOnGet = nil
	if got := binding(); got == original {
		t.Fatal("checker argument order was not bound to approval")
	}
	if _, err := s.infer(ctx, root, req); !errors.Is(err, ErrBinding) {
		t.Fatalf("workspace changed since review: %v", err)
	}
}

func TestWorkspaceCheckRequiresExplicitConnectedDeployment(t *testing.T) {
	for _, profile := range []string{"connected", "", "restricted", "air-gapped"} {
		t.Run(fmt.Sprintf("profile=%q", profile), func(t *testing.T) {
			t.Setenv("TUKTUK_PROFILE", profile)
			var gets atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Error("unexpected provider inference")
				}
				gets.Add(1)
				io.WriteString(w, localCatalog)
			}))
			defer server.Close()
			root := testRoot(t)
			w := workspace.Grant{ID: "staged", Files: []string{"main.go"}, Tools: []string{"read_file", "run_check"}, Check: &workspace.Check{
				Path: "/opt/checker", Args: []string{"synthetic"}, SHA256: strings.Repeat("a", 64),
			}}
			writeConfig(t, root, config{Profile: "connected", Accounts: map[string]grant{
				"lab": {Mode: "local", URL: server.URL + "/v1", Models: []string{"demo", "hidden"}, Inspection: inspectionPolicy{regexp.MustCompile(`^blocked$`)}, Workspaces: map[string]workspace.Grant{"demo": w, "hidden": w}},
			}})
			ctx := t.Context()
			accounts, err := List(ctx, root)
			if err != nil || len(accounts) != 1 {
				t.Fatalf("discovery: %+v, %v", accounts, err)
			}
			a := accounts[0]
			if _, ok := a.Workspaces["hidden"]; ok {
				t.Fatal("discovery exposed the grant of a model outside the live catalog")
			}
			preview := a.Workspaces["demo"]
			binding := a.Binding
			if profile == "air-gapped" {
				if len(a.Workspaces) != 0 || binding != "" || gets.Load() != 0 {
					t.Fatalf("air-gapped discovery exposed a workspace: %+v", a)
				}
				binding = strings.Repeat("a", 64)
			} else if profile != "connected" && (preview.Check != nil || !slices.Equal(preview.Tools, []string{"read_file"})) {
				t.Fatalf("discovery exposed a prohibited checker: %+v", preview)
			}
			before := gets.Load()
			tools := []string{"run_check"}
			current, err := Workspace(ctx, root, "lab", "demo", binding, tools)
			if profile == "connected" {
				if err != nil || current.Check == nil || preview.Check == nil || !slices.Contains(preview.Tools, "run_check") {
					t.Fatalf("connected checker not granted: %+v, %v", current, err)
				}
				return
			}
			if !errors.Is(err, ErrDisabled) {
				t.Fatalf("checker was not denied: %v", err)
			}
			req := TextRequest{Account: "lab", Model: "demo", Prompt: "review", Binding: binding,
				Agent: &AgentContext{Goal: "review", Tools: tools, Workspace: w.ID}}
			if _, err := Infer(ctx, root, req); !errors.Is(err, ErrDisabled) {
				t.Fatalf("checker plan was not denied on first turn: %v", err)
			}
			if gets.Load() != before {
				t.Fatal("denied checker plan contacted provider")
			}
		})
	}
}

func TestAgentInspectsDecodedEditObservation(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "restricted")
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("provider contacted for a blocked edit observation")
	}))
	defer server.Close()
	root := testRoot(t)
	tools := []string{"edit_file", "edit", "write"}
	w := workspace.Grant{ID: "staged", Files: []string{"private.go", "safe.go"}, Tools: tools}
	writeConfig(t, root, config{Accounts: map[string]grant{
		"lab": {
			Mode: "local", URL: server.URL + "/v1", Models: []string{"demo"}, Workspaces: map[string]workspace.Grant{"demo": w},
			Inspection: inspectionPolicy{regexp.MustCompile(`^private\.go$`), regexp.MustCompile(`^private\nfield$`)},
		},
	}})
	for _, tc := range []struct{ tool, input string }{
		{"edit_file", `{"path":"private.go","old":"before","new":"after"}`},
		{"edit_file", `{"path":"safe.go","old":"private\nfield","new":"after"}`},
		{"edit_file", `{"path":"safe.go","old":"before","new":"private\nfield"}`},
		{"edit", `{"path":"safe.go","edits":[{"oldText":"a","newText":"b"},{"oldText":"x","newText":"private\nfield"}]}`},
		{"write", `{"path":"safe.go","content":"private\nfield"}`},
	} {
		const goal = "Review the change."
		history := []agent.Observation{{Tool: tc.tool, Input: tc.input, Result: "applied"}}
		for _, revised := range []bool{false, true} {
			if revised {
				history[0].Result = "not applied"
				history[0].Feedback = "Return the proposal for changes."
			}
			prompt := agent.CurrentProtocol.TurnPrompt(goal, tools, history, 2, 3)
			req := TextRequest{Account: "lab", Model: "demo", Prompt: prompt, Binding: strings.Repeat("a", 64),
				Agent: &AgentContext{Goal: goal, History: history, Tools: tools, Workspace: w.ID}}
			if out, err := Infer(t.Context(), root, req); out.Text != "" || !errors.Is(err, ErrSensitiveInput) || strings.Contains(err.Error(), "private") {
				t.Fatalf("decoded edit payload was not privately blocked (revised=%t): %q, %v", revised, out.Text, err)
			}
		}
	}
}
