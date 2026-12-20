package model

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/agent"
	"tuktuk/internal/workspace"
)

func TestNativeLocalHTTPRoundTrip(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root := testRoot(t)
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/v1/models":
			fmt.Fprint(w, localCatalog)
		case req.Method == http.MethodPost && req.URL.Path == "/v1/responses":
			var body struct {
				Input []struct {
					turnInput
					Type      string `json:"type"`
					CallID    string `json:"call_id"`
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
					Output    string `json:"output"`
				} `json:"input"`
				Tools []wireTool `json:"tools"`
			}
			if err := json.UnmarshalRead(req.Body, &body); err != nil || len(body.Input) < 3 {
				t.Errorf("invalid provider request: %+v, %v", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for i, want := range []turnInput{{"user", "Use simple arithmetic"}, {"assistant", "Ready"}, {"user", "2 + 3"}} {
				if body.Input[i].turnInput != want {
					t.Errorf("message %d: %+v, want %+v", i, body.Input[i], want)
				}
			}
			if posts.Add(1) == 1 {
				if len(body.Input) != 3 || len(body.Tools) != 2 || body.Tools[0].Name != "calculate" || body.Tools[1].Name != "text_stats" {
					t.Errorf("incorrect initial tools/history: %+v", body)
				} else if schema := body.Tools[0].Parameters; schema == nil || schema.Type != "object" || schema.Additional ||
					!slices.Equal(schema.Required, []string{"input"}) || schema.Properties["input"].Type != "string" {
					t.Errorf("incorrect calculate schema: %+v", schema)
				}
				fmt.Fprint(w, `{"status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"calc:1","name":"calculate","arguments":"{\"input\":\"2+3\"}","status":"completed"}]}`)
				return
			}
			if len(body.Input) != 5 || body.Tools != nil {
				t.Errorf("incorrect final tools/history: %+v", body)
			} else {
				call, result := body.Input[3], body.Input[4]
				if call.Type != "function_call" || call.Name != "calculate" || call.CallID != "calc:1" || call.Arguments != `{"input":"2+3"}` ||
					result.Type != "function_call_output" || result.CallID != call.CallID || result.Output != "5" {
					t.Errorf("incorrect correlated exchange: %+v %+v", call, result)
				}
			}
			fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"/find file never-execute"}]}]}`)
		default:
			t.Errorf("unexpected provider request: %s %s", req.Method, req.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	writeConfig(t, root, config{Accounts: map[string]grant{
		"lab": {Mode: "local", URL: server.URL + "/v1", Models: []string{"demo"}},
	}})
	s := service{transport: newTransport()}
	accounts, err := s.list(t.Context(), root)
	if err != nil || len(accounts) != 1 || accounts[0].Binding == "" {
		t.Fatalf("account list: %+v, %v", accounts, err)
	}
	const prompt = `["Use simple arithmetic","Ready","2 + 3"]`
	input := TextRequest{Account: "lab", Model: "demo", Binding: accounts[0].Binding, Prompt: prompt, Chat: true,
		Agent: &AgentContext{Goal: prompt, Tools: []string{"calculate", "text_stats"}, Turn: 1, MaxTurns: 2}}
	out, err := s.infer(t.Context(), root, input)
	if err != nil || out.Text != "" || out.Call == nil || *out.Call != (agent.Observation{Tool: "calculate", Input: "2+3", CallID: "calc:1"}) {
		t.Fatalf("first native reply: %+v, %v", out, err)
	}
	observation, err := agent.Observe(out.Call.Tool, out.Call.Input, input.Agent.Tools)
	if err != nil {
		t.Fatal(err)
	}
	observation.CallID = out.Call.CallID
	input.Agent.History = []agent.Observation{*observation}
	input.Agent.Turn++
	out, err = s.infer(t.Context(), root, input)
	if err != nil || out != (TextOutput{Text: "/find file never-execute"}) || posts.Load() != 2 {
		t.Fatalf("final reply: %+v, %v, posts=%d", out, err, posts.Load())
	}
}

func TestNativeHistoryPolicyBeforeDispatch(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	for _, tc := range []struct {
		name, pattern, rule, action string
		observation                 agent.Observation
		want                        error
	}{
		{"legacy nested argument", "^never-share$", "nevermatch", "allow",
			agent.Observation{Tool: "find_path", Input: `{"kind":"file","name":"never-share"}`, Result: agent.FindPrivate, CallID: "call_1"}, ErrSensitiveInput},
		{"classified nested argument", "nevermatch", "^never-share$", "deny",
			agent.Observation{Tool: "find_path", Input: `{"kind":"file","name":"never-share"}`, Result: agent.FindPrivate, CallID: "call_1"}, ErrGovernanceBlocked},
		{"classified nested result", "nevermatch", "^never-share$", "deny",
			agent.Observation{Tool: "text_stats", Input: "hello", Result: `{"data":"\u006eever-share"}`, CallID: "call_1"}, ErrGovernanceBlocked},
		{"classify outbound role", "nevermatch", "^function_call_output$", "deny",
			agent.Observation{Tool: "text_stats", Input: "hello", Result: `{"bytes":5}`, CallID: "call_1"}, ErrGovernanceBlocked},
		{"inspect outbound role", "^function_call_output$", "nevermatch", "allow",
			agent.Observation{Tool: "text_stats", Input: "hello", Result: `{"bytes":5}`, CallID: "call_1"}, ErrSensitiveInput},
		{"redact nested data but keep correlation", "nevermatch", "^never-share$", "redact",
			agent.Observation{Tool: "text_stats", Input: "never-share", Result: `{"data":"\u006eever-share"}`, CallID: "call_1"}, nil},
		{"do not send operator results", "nevermatch", "nevermatch", "allow",
			agent.Observation{Tool: "find_path", Input: findArgs, Result: "/private/matches/gummy", CallID: "call_1"}, errContractInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := testRoot(t)
			writeGovernanceFixture(t, root, fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":"http://127.0.0.1:1234/v1","models":["demo"],"pii_patterns":[%q]}},
				"governance":{"rules":{"private":%q},"models":{"lab":{"url":"http://127.0.0.1:1234/v1","models":{"demo":{"private":%q}}}}}}`, tc.pattern, tc.rule, tc.action))
			posts := 0
			s := service{transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodGet {
					return wireResponse(http.StatusOK, localCatalog)
				}
				posts++
				var body struct {
					Input []struct {
						CallID    string `json:"call_id"`
						Arguments string `json:"arguments"`
						Output    string `json:"output"`
					} `json:"input"`
				}
				if err := json.UnmarshalRead(req.Body, &body); err != nil || len(body.Input) != 3 ||
					body.Input[1].CallID != "call_1" || body.Input[2].CallID != "call_1" ||
					body.Input[1].Arguments != `{"input":"[REDACTED]"}` || body.Input[2].Output != redactionMarker {
					t.Fatalf("unredacted or uncorrelated payload: %+v, %v", body, err)
				}
				return wireResponse(http.StatusOK, localTurn)
			})}
			accounts, err := s.list(t.Context(), root)
			if err != nil || len(accounts) != 1 || accounts[0].Binding == "" {
				t.Fatalf("account list: %+v, %v", accounts, err)
			}
			const prompt = `["Please continue"]`
			out, err := s.infer(t.Context(), root, TextRequest{Account: "lab", Model: "demo", Binding: accounts[0].Binding, Prompt: prompt, Chat: true,
				Agent: &AgentContext{Goal: prompt, Tools: []string{tc.observation.Tool}, History: []agent.Observation{tc.observation}, Turn: 2, MaxTurns: 2}})
			if tc.want != nil {
				if posts != 0 || out != (TextOutput{}) || !errors.Is(err, tc.want) || strings.Contains(err.Error(), "never-share") {
					t.Fatalf("blocked history: %+v, %v, posts=%d", out, err, posts)
				}
			} else if err != nil || out.Text == "" || out.Call != nil || posts != 1 {
				t.Fatalf("permitted history: %+v, %v, posts=%d", out, err, posts)
			}
		})
	}
}

func TestNativeStagedFindHistoryRequiresCurrentPaths(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root := testRoot(t)
	writeConfig(t, root, config{Accounts: map[string]grant{
		"lab": {Mode: "local", URL: "http://127.0.0.1:1234/v1", Models: []string{"demo"},
			Workspaces: map[string]workspace.Grant{"demo": {ID: "work", Files: []string{"granted/main.go"}, Tools: []string{"find"}}}},
	}})
	s := service{transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet {
			t.Fatal("disclosure to provider after workspace grant exclusion")
		}
		return wireResponse(http.StatusOK, localCatalog)
	})}
	accounts, err := s.list(t.Context(), root)
	if err != nil || len(accounts) != 1 || accounts[0].Binding == "" {
		t.Fatalf("account list: %+v, %v", accounts, err)
	}
	const prompt = `["Find Go files"]`
	out, err := s.infer(t.Context(), root, TextRequest{Account: "lab", Model: "demo", Binding: accounts[0].Binding, Prompt: prompt, Chat: true,
		Agent: &AgentContext{Goal: prompt, Tools: []string{"find_path", "find"}, Workspace: "work", Turn: 2, MaxTurns: 3,
			History: []agent.Observation{{Tool: "find", Input: "*.go", Result: "removed/old.go", CallID: "call_1"}}}})
	if !errors.Is(err, ErrNotAllowed) || out != (TextOutput{}) {
		t.Fatalf("out-of-grant staged discovery history: %+v, %v", out, err)
	}
}

func TestNativeScalarArgumentsAndReusedID(t *testing.T) {
	calls := &nativeTurn{tools: []string{"calculate", "text_stats", "find", "read_file", "search", "go_diagnostics"},
		history: []nativeObservation{{id: "already_used"}}}
	for _, tc := range []struct{ name, args, value string }{
		{"calculate", `{"input":"1+2"}`, "1+2"},
		{"text_stats", `{"input":"x\ny"}`, "x\ny"},
		{"find", `{"pattern":"**/*.go"}`, "**/*.go"},
		{"read_file", `{"path":"src/main.go"}`, "src/main.go"},
		{"search", `{"query":"token"}`, "token"},
		{"go_diagnostics", `{"path":"src/main.go"}`, "src/main.go"},
	} {
		out, err := calls.parseCall("tool.2:1", tc.name, []byte(tc.args))
		if err != nil || out.Text != "" || out.Call == nil || *out.Call != (agent.Observation{Tool: tc.name, Input: tc.value, CallID: "tool.2:1"}) {
			t.Fatalf("%s call: %+v, %v", tc.name, out, err)
		}
	}
	for _, tc := range []struct{ id, args string }{
		{"already_used", `{"input":"1+2"}`}, {"", `{"input":"1+2"}`}, {"invalid/id", `{"input":"1+2"}`},
		{"call_2", `{"input":null}`}, {"call_2", `{"input":3}`}, {"call_2", `{"path":"1+2"}`},
		{"call_2", `{"input":"1+2","input":"3"}`}, {"call_2", `{"input":"1+2","other":false}`}, {"call_2", `{"input":"1+2"`},
	} {
		if out, err := calls.parseCall(tc.id, "calculate", []byte(tc.args)); !errors.Is(err, ErrUncertain) || out != (TextOutput{}) {
			t.Fatalf("invalid call %q %s: %+v, %v", tc.id, tc.args, out, err)
		}
	}
}
