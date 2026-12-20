package engine_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/home"
)

type responsesItem struct {
	Type    string `json:"type"`
	ID      string `json:"call_id"`
	Role    string `json:"role"`
	Content string `json:"content"`
	Output  string `json:"output"`
}

type nativeRequest struct {
	Input []responsesItem `json:"input"`
	Tools []struct {
		Name string `json:"name"`
	} `json:"tools"`
}

func nativeProvider(t *testing.T, reply func(http.ResponseWriter, int32, nativeRequest)) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var posts, catalogs atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v1/models":
			catalogs.Add(1)
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
		case "/v1/responses":
			var body nativeRequest
			if err := json.UnmarshalRead(req.Body, &body); err != nil {
				t.Errorf("invalid request: %v", err)
				http.Error(w, "invalid", http.StatusBadRequest)
				return
			}
			reply(w, posts.Add(1), body)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &posts, &catalogs
}

func nativeCall(t *testing.T, w http.ResponseWriter, id, tool, args string) {
	t.Helper()
	fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","name":%q,"call_id":%q,"arguments":%s}]}`, tool, id, mustModelJSON(t, args))
}

func nativeChat(t *testing.T, root *os.Root, req engine.ChatRequest) (*engine.Engine, engine.View, engine.ModelRequest) {
	t.Helper()
	e := reopen(t, root)
	v, err := e.StartChat(actor, req)
	if err != nil {
		t.Fatal(err)
	}
	if p := v.Task.Model; v.Status != "pending" || p == nil || p.Prompt != req.Prompt || p.Agent == nil ||
		p.Agent.Turn != 1 || p.Agent.Workspace != "" || len(p.Agent.History) != 0 ||
		p.Agent.MaxTurns != req.MaxTurns || !slices.Equal(p.Agent.Tools, req.Tools) {
		t.Fatalf("incorrect native consent preview: %+v", v.Task.Model)
	}
	return e, v, engine.ModelRequest{TaskID: v.ID, Seq: v.Task.Model.Seq, Binding: modelBinding(t, root), CommandID: "consent", MaxTurns: req.MaxTurns}
}

func TestNativeChatConsentAndToolReplay(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "")
	root := fresh(t)
	const source = "package demo\nconst witness = 5\n"
	const answer = "/find folder just-text"
	want := []agent.Observation{
		{Tool: "calculate", CallID: "math.1", Input: "2+3", Result: "5"},
		{Tool: "read_file", CallID: "read.2", Input: "demo.go", Result: source},
	}
	var seen atomic.Int32
	srv, posts, catalogs := nativeProvider(t, func(w http.ResponseWriter, turn int32, req nativeRequest) {
		if len(req.Input) == 0 || req.Input[0].Role != "user" || req.Input[0].Content != "  Use two tools.  " {
			t.Errorf("provider did not receive the pinned chat: %+v", req.Input)
		}
		if turn != seen.Load()+1 {
			t.Errorf("provider started turn %d before committed tool callback", turn)
		}
		wantTools := []string{"calculate", "read_file"}
		if turn == 3 {
			wantTools = nil
		}
		var tools []string
		for _, decl := range req.Tools {
			tools = append(tools, decl.Name)
		}
		if !slices.Equal(tools, wantTools) {
			t.Errorf("turn %d tools %v, want %v", turn, tools, wantTools)
		}
		if turn > 3 || len(req.Input) != 1+2*int(turn-1) {
			t.Errorf("turn %d unexpected correlated history: %+v", turn, req.Input)
			return
		}
		for i, o := range want[:turn-1] {
			call, output := req.Input[1+i*2], req.Input[2+i*2]
			if call.Type != "function_call" || call.ID != o.CallID || output.Type != "function_call_output" ||
				output.ID != o.CallID || output.Output != o.Result || output.Role != "" {
				t.Errorf("turn %d lost correlation or resent an observation as text: %+v %+v", turn, call, output)
			}
		}
		switch turn {
		case 1:
			nativeCall(t, w, "math.1", "calculate", `{"input":"2+3"}`)
		case 2:
			nativeCall(t, w, "read.2", "read_file", `{"path":"demo.go"}`)
		case 3:
			agentResponse(t, w, answer)
		}
	})
	if err := home.Dir(root, "workspaces/app"); err != nil {
		t.Fatal(err)
	}
	if err := home.Atomic(root, "workspaces/app/demo.go", []byte(source)); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":"%s/v1","models":["demo"],"workspaces":{"demo":{"id":"app","files":["demo.go"],"tools":["read_file"]}}}}}`, srv.URL)
	if err := home.Atomic(root, "models.json", []byte(config)); err != nil {
		t.Fatal(err)
	}
	request := engine.ChatRequest{CommandID: "chat", Account: "lab", Model: "demo", Prompt: `[ "  Use two tools.  " ]`, Tools: []string{"calculate", "read_file"}, MaxTurns: 3}
	e, start, cmd := nativeChat(t, root, request)
	changed := request
	changed.Tools = []string{"read_file", "calculate"}
	if _, err := e.StartChat(actor, changed); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("changing the pinned tool list reused the command", err)
	}
	if _, err := e.Model(actor, start.ID, cmd); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("staged tool authorized without a workspace", err)
	}
	cmd.Workspace, cmd.MaxTurns = "app", 0
	if _, err := e.Model(actor, start.ID, cmd); !errors.Is(err, engine.ErrConflict) || posts.Load() != 0 {
		t.Fatal("plain model consent authorized an agent", err)
	}
	cmd.MaxTurns = request.MaxTurns
	v, err := e.ModelToolStream(actor, start.ID, cmd, nil, func(ctx context.Context, o agent.Observation) {
		idx := seen.Add(1)
		live := snapshot(t, e, start.ID)
		if idx > 2 || ctx.Err() != nil || len(live.Task.ToolCalls) != int(idx) || o != want[idx-1] {
			t.Errorf("streamed uncommitted or incorrect observation: %+v %+v", o, live.Task.ToolCalls)
		}
	})
	if err != nil || v.Status != "completed" || v.Task.Output == nil || *v.Task.Output != answer || v.Task.OutputKind != "" ||
		posts.Load() != 3 || !reflect.DeepEqual(v.Task.ToolCalls, want) {
		t.Fatalf("native completion did not preserve only real calls: %+v, %v", v.Task, err)
	}
	if err := root.Remove("workspaces/app/demo.go"); err != nil {
		t.Fatal(err)
	}
	counts := [2]int32{posts.Load(), catalogs.Load()}
	e = reopen(t, root)
	replayed, err := e.ModelToolStream(actor, start.ID, cmd, nil, func(context.Context, agent.Observation) {
		t.Error("replayed native tool callback")
	})
	if err != nil || !reflect.DeepEqual(replayed.Task.ToolCalls, want) || counts != [2]int32{posts.Load(), catalogs.Load()} {
		t.Fatal("completed replay reread a file or redispatched inference", err)
	}
	session, err := e.Session(start.ID)
	if err != nil || !slices.Equal(session.Messages, []string{"  Use two tools.  ", answer}) || !slices.Equal(session.ToolCalls, want) {
		t.Fatalf("session mixed tools with chat messages: %+v, %v", session, err)
	}
}

func TestNativeChatDeniesCallsOutsideConsent(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "")
	for _, scenario := range []string{"ungranted", "last-turn", "reused-id"} {
		t.Run(scenario, func(t *testing.T) {
			root := fresh(t)
			srv, posts, _ := nativeProvider(t, func(w http.ResponseWriter, turn int32, req nativeRequest) {
				if scenario == "ungranted" {
					nativeCall(t, w, "not-granted", "text_stats", `{"input":"do not run"}`)
					return
				}
				if scenario == "last-turn" && turn == 2 && len(req.Tools) != 0 {
					t.Error("last attempt advertised tools")
				}
				nativeCall(t, w, "once", "calculate", `{"input":"8*9"}`)
			})
			configureModel(t, root, srv.URL)
			turns := 2
			if scenario == "reused-id" {
				turns = 3
			}
			e, start, cmd := nativeChat(t, root, engine.ChatRequest{CommandID: "chat", Account: "lab", Model: "demo", Prompt: `["calculate"]`, Tools: []string{"calculate"}, MaxTurns: turns})
			v, err := e.Model(actor, start.ID, cmd)
			wantCalls := 1
			if scenario == "ungranted" {
				wantCalls = 0
			}
			if err != nil || v.Status == "completed" || v.Task.Output != nil || len(v.Task.ToolCalls) != wantCalls || posts.Load() != int32(wantCalls+1) {
				t.Fatalf("denied call ran or was retried: %+v, %v", v.Task, err)
			}
		})
	}
}

func TestPlainChatNeverEnablesTools(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "")
	const command = "/find folder private"
	root := fresh(t)
	srv, posts, _ := nativeProvider(t, func(w http.ResponseWriter, _ int32, req nativeRequest) {
		if len(req.Tools) != 0 || len(req.Input) != 1 || !strings.Contains(req.Input[0].Content, "find the folder") {
			t.Errorf("plain chat enabled the agent: %+v", req)
		}
		agentResponse(t, w, command)
	})
	configureModel(t, root, srv.URL)
	e := reopen(t, root)
	v, err := e.StartChat(actor, engine.ChatRequest{CommandID: "chat", Account: "lab", Model: "demo", Prompt: `["Please find the folder on my machine"]`})
	if err != nil || v.Task.Model == nil || v.Task.Model.Agent != nil {
		t.Fatalf("missing text-only preview: %+v, %v", v.Task, err)
	}
	v, err = e.Model(actor, v.ID, engine.ModelRequest{TaskID: v.ID, Seq: v.Task.Model.Seq, Binding: modelBinding(t, root), CommandID: "consent"})
	if err != nil || v.Status != "completed" || v.Task.Output == nil || *v.Task.Output != command || len(v.Task.ToolCalls) != 0 || posts.Load() != 1 {
		t.Fatalf("text was interpreted or dropped: %+v, %v", v.Task, err)
	}
}
