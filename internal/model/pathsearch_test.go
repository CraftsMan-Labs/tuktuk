package model

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"tuktuk/internal/agent"
	"tuktuk/internal/pathsearch"
)

const (
	findArgs           = `{"kind":"folder","name":"gummy"}`
	findResponseItem   = `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"find_path","arguments":"{\"kind\":\"folder\",\"name\":\"gummy\"}","status":"completed"}`
	findResponseJSON   = `{"status":"completed","usage":{"output_tokens":5},"output":[` + findResponseItem + `]}`
	findCompletionCall = `{"type":"function","id":"call_1","function":{"name":"find_path","arguments":"{\"kind\":\"folder\",\"name\":\"gummy\"}"}}`
	findCompletionJSON = `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[` + findCompletionCall + `]},"finish_reason":"tool_calls"}],"usage":{"completion_tokens":5}}`
	findAnthropicBlock = `{"type":"tool_use","id":"toolu_1","name":"find_path","input":` + findArgs + `}`
	findAnthropicJSON  = `{"type":"message","role":"assistant","content":[` + findAnthropicBlock + `],"stop_reason":"tool_use","usage":{"output_tokens":5}}`

	findResponseTerminal = `data: {"type":"response.completed","response":` + findResponseJSON + "}\n\n"
	findResponseEvents   = `data: {"type":"response.output_text.delta","delta":"Let me check."}

data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"find_path","arguments":"","status":"in_progress"}}

data: {"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_1","delta":"{\"kind\":\"folder\","}

data: {"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_1","delta":"\"name\":\"gummy\"}"}

data: {"type":"response.function_call_arguments.done","output_index":0,"item_id":"fc_1","arguments":"{\"kind\":\"folder\",\"name\":\"gummy\"}"}

data: {"type":"response.output_item.done","output_index":0,"item":` + findResponseItem + "}\n\n"

	findCompletionEvents = `data: {"choices":[{"delta":{"content":"Let me check."},"finish_reason":null}]}

data: {"choices":[{"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"find_path","arguments":"{\"kind\":\"folder\","}}]},"finish_reason":null}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"name\":\"gummy\"}"}}]},"finish_reason":null}]}

data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"completion_tokens":5}}

` + completionDone

	findAnthropicEvents = `data: {"type":"message_start","message":{"type":"message","role":"assistant","content":[]}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Let me check."}}

data: {"type":"content_block_stop","index":0}

data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"find_path","input":{}}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"kind\":\"folder\","}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"name\":\"gummy\"}"}}

data: {"type":"content_block_stop","index":1}

data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}

data: {"type":"message_stop"}

`
)

func TestNativeFindRouting(t *testing.T) {
	const prompt = "Where is gummy.py and what does it do?"
	const shared = pathsearch.SharedPrefix + "print(\"gummy\")\n"
	for _, tc := range []struct {
		name, profile, mode, prompt, body, media, reply string
		chat, advertised                               bool
	}{
		{"legacy Responses", "", "local", `["` + prompt + `"]`, findResponseJSON, "application/json", agent.FindPrivate, true, true},
		{"declined Responses", "", "local", `["` + prompt + `"]`, findResponseJSON, "application/json", agent.FindDeclined, true, true},
		{"API Responses", "connected", "api", `["` + prompt + `"]`, findResponseJSON, "application/json", shared, true, true},
		{"ChatGPT Events", "connected", "chatgpt", `["` + prompt + `"]`, findResponseEvents + findResponseTerminal, "text/event-stream", shared, true, true},
		{"ChatGPT JSON", "connected", "chatgpt", `["` + prompt + `"]`, findResponseJSON, "application/json; charset=utf-8", shared, true, true},
		{"Chat Completions", "connected", "custom", `["` + prompt + `"]`, findCompletionEvents, "text/event-stream", shared, true, true},
		{"Anthropic", "connected", "anthropic", `["` + prompt + `"]`, findAnthropicEvents, "text/event-stream", shared, true, true},
		{"restricted chat", "restricted", "local", `["` + prompt + `"]`, findResponseJSON, "application/json", "", true, false},
		{"workflow", "connected", "local", "Find a folder on my computer", findResponseJSON, "application/json", "", false, false},
		{"plain chat", "connected", "local", `["Find a folder on my computer"]`, findResponseJSON, "application/json", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TUKTUK_PROFILE", tc.profile)
			args, providerBody := findArgs, tc.body
			if tc.advertised {
				asFile := strings.NewReplacer("folder", "file", "gummy", "gummy.py")
				args, providerBody = asFile.Replace(args), asFile.Replace(providerBody)
			}
			root := testRoot(t)
			g := grant{Mode: tc.mode, Models: []string{"demo"}}
			switch tc.mode {
			case "local":
				g.URL = "http://127.0.0.1:1234/v1"
				g.Inspection = inspectionPolicy{regexp.MustCompile(`^private$`)}
				g.FileSharing = map[string]string{"demo": "private"}
			case "api":
				g.Key = "fixture-key"
			case "custom", "anthropic":
				g.URL, g.Key = "https://gateway.example/v1", "fixture-key"
			}
			writeConfig(t, root, config{Profile: "connected", Accounts: map[string]grant{"lab": g}})
			posts := 0
			s := service{
				token: func(context.Context, *os.Root, string, func() bool) (string, string, error) {
					return "fixture-session", "fixture-account", nil
				},
				transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if req.Method == http.MethodGet {
						if tc.mode == "chatgpt" {
							return wireResponse(http.StatusOK, `{"models":[{"slug":"demo","visibility":"list"}]}`)
						}
						return wireResponse(http.StatusOK, localCatalog)
					}
					posts++
					var request struct {
						Tools        []wireTool           `json:"tools"`
						Instructions string               `json:"instructions"`
						System       string               `json:"system"`
						Parallel     *bool                `json:"parallel_tool_calls"`
						ToolChoice   *anthropicToolChoice `json:"tool_choice"`
						Input        []jsontext.Value     `json:"input"`
						Messages     []jsontext.Value     `json:"messages"`
					}
					if err := json.UnmarshalRead(req.Body, &request); err != nil {
						t.Fatal(err)
					}
					messages := request.Input
					if tc.mode == "custom" || tc.mode == "anthropic" {
						messages = request.Messages
					}
					guide := request.Instructions
					switch tc.mode {
					case "anthropic":
						guide = request.System
					case "custom":
						if len(messages) > 0 {
							var first turnInput
							if err := json.Unmarshal(messages[0], &first); err != nil {
								t.Fatal(err)
							}
							if first.Role == "system" {
								guide, messages = first.Content, messages[1:]
							}
						}
					}
					if posts == 2 {
						if len(messages) != 3 || request.Tools != nil {
							t.Fatalf("final attempt must carry history but no tools: %+v", request)
						}
						if !strings.Contains(guide, "does not reveal matches") || strings.Contains(guide, "does not include the local path") != (tc.mode != "local") {
							t.Fatalf("follow-up lacks evidence guidance: %q", guide)
						}
						wantLocationHint := tc.reply == agent.FindPrivate || tc.reply == shared
						if strings.Contains(guide, "any matching paths shown alongside your reply") != wantLocationHint {
							t.Fatalf("location guidance for %q: %q", tc.reply, guide)
						}
						assertFindHistory(t, tc.mode, messages[1:], args, tc.reply)
						body := localTurn
						if tc.mode == "custom" {
							body = `{"choices":[{"message":{"role":"assistant","content":"Only the operator can see matches."},"finish_reason":"stop"}]}`
						} else if tc.mode == "anthropic" {
							body = anthropicReply
						}
						res, err := wireResponse(http.StatusOK, body)
						res.Header = http.Header{"Content-Type": {"application/json"}}
						return res, err
					}
					if len(messages) != 1 {
						t.Fatalf("expected one original message, got %v", messages)
					}
					var first turnInput
					if err := json.Unmarshal(messages[0], &first); err != nil || first.Role != "user" {
						t.Fatalf("native guidance replaced the user message: %s, %v", messages[0], err)
					}
					if !tc.advertised {
						if request.Tools != nil || guide != "" {
							t.Fatal("native tools or guidance sent for an ineligible turn")
						}
					} else {
						if first.Content != prompt || !strings.Contains(guide, "before saying you cannot access a file") ||
							!strings.Contains(guide, "call find_path with kind file and its literal basename") ||
							!strings.Contains(guide, "where it is and what it does") || strings.Contains(guide, "matching paths shown alongside") {
							t.Fatalf("provider did not receive actionable named-file guidance: %q", guide)
						}
						if len(request.Tools) != 1 {
							t.Fatalf("tool count = %d", len(request.Tools))
						}
						decl := request.Tools[0]
						if tc.mode == "custom" {
							if decl.Type != "function" || decl.Function == nil {
								t.Fatal("missing Chat Completions function wrapper")
							}
							decl = *decl.Function
						} else if tc.mode != "anthropic" && decl.Type != "function" {
							t.Fatal("missing Responses function type")
						}
						schema := decl.Parameters
						if tc.mode == "anthropic" {
							schema = decl.InputSchema
						}
						if decl.Name != "find_path" || schema == nil || schema.Type != "object" || schema.Additional ||
							strings.Join(schema.Required, ",") != "kind,name" ||
							strings.Join(schema.Properties["kind"].Enum, ",") != "file,folder,any" ||
							schema.Properties["name"].Type != "string" {
							t.Fatalf("incorrect tool declaration: %+v", decl)
						}
						if tc.mode == "anthropic" {
							if request.ToolChoice == nil || !request.ToolChoice.DisableParallel {
								t.Fatal("Anthropic must disable parallel tool use")
							}
						} else if request.Parallel == nil || *request.Parallel {
							t.Fatal("parallel tool calls must be disabled")
						}
					}
					res, err := wireResponse(http.StatusOK, providerBody)
					res.Header = http.Header{"Content-Type": {tc.media}}
					return res, err
				}),
			}
			list, err := s.list(t.Context(), root)
			if err != nil || len(list) != 1 || list[0].Status != "ready" || list[0].LocalFind != (tc.profile != "restricted") {
				t.Fatalf("catalog = %+v, %v", list, err)
			}
			input := TextRequest{Account: "lab", Model: "demo", Binding: list[0].Binding, Prompt: tc.prompt, Chat: tc.chat}
			var deltas strings.Builder
			if tc.media == "text/event-stream" {
				input.OnDelta = func(_ context.Context, text string) { deltas.WriteString(text) }
			}
			if tc.advertised {
				input.Agent = &AgentContext{Goal: input.Prompt, Tools: []string{"find_path"}, Turn: 1, MaxTurns: 2}
			}
			out, err := s.infer(t.Context(), root, input)
			if !tc.advertised {
				if posts != 1 || out != (TextOutput{}) || !errors.Is(err, ErrUncertain) {
					t.Fatalf("unsolicited call = %+v, %v, %d posts", out, err, posts)
				}
				if tc.profile == "restricted" {
					input.Agent = &AgentContext{Goal: input.Prompt, Tools: []string{"find_path"}, Turn: 1, MaxTurns: 2}
					if out, err := s.infer(t.Context(), root, input); posts != 1 || out != (TextOutput{}) || !errors.Is(err, ErrDisabled) {
						t.Fatalf("locked Find = %+v, %v, %d posts", out, err, posts)
					}
				}
				return
			}
			if posts != 1 || err != nil || !isFindCall(out, findCallID(tc.mode), args) || deltas.Len() != 0 {
				t.Fatalf("provider posts = %d, result = %+v, %v; deltas %q", posts, out, err, deltas.String())
			}
			observation := *out.Call
			observation.Result = tc.reply
			input.Agent.History = []agent.Observation{observation}
			input.Agent.Turn++
			out, err = s.infer(t.Context(), root, input)
			if err != nil || posts != 2 || out.Text == "" || out.Call != nil {
				t.Fatalf("continuation = %+v, %v, %d posts", out, err, posts)
			}
			if tc.reply == agent.FindPrivate {
				input.Agent.History[0].Input = `{"kind":"file","name":"gummy.py"}`
				input.Agent.History[0].Result = pathsearch.SharedPrefix + "print(1)\n"
				if out, err = s.infer(t.Context(), root, input); !errors.Is(err, ErrDisabled) || out != (TextOutput{}) || posts != 2 {
					t.Fatalf("private mode leaked a file: %+v, %v, %d posts", out, err, posts)
				}
			}
		})
	}
}

func TestFindSharingAuthority(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root := testRoot(t)
	const endpoint = "http://127.0.0.1:1234/v1"
	g := grant{Mode: "local", URL: endpoint, Models: []string{"demo", "offline"},
		Inspection: inspectionPolicy{regexp.MustCompile(`^secret$`)}}
	c := config{Accounts: map[string]grant{"lab": g}}
	writeConfig(t, root, c)
	s := service{transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() != endpoint+"/models" {
			t.Fatalf("unexpected provider exchange: %s %s", req.Method, req.URL)
		}
		return wireResponse(http.StatusOK, localCatalog)
	})}
	ctx := t.Context()
	list, err := s.list(ctx, root)
	if err != nil || len(list) != 1 || !list[0].LocalFind || len(list[0].FileSharing) != 1 || list[0].FileSharing["demo"] != "ask" {
		t.Fatalf("default live sharing modes: %+v, %v", list, err)
	}
	binding := list[0].Binding
	if mode, err := s.findSharing(ctx, root, "lab", "demo", binding); err != nil || mode != "ask" {
		t.Fatalf("default bound mode: %q, %v", mode, err)
	}
	if mode, err := s.findSharing(ctx, root, "lab", "offline", binding); !errors.Is(err, ErrNotAllowed) || mode != "" {
		t.Fatalf("offline model has sharing mode: %q, %v", mode, err)
	}
	g.FileSharing = map[string]string{"demo": "selected", "offline": "ask"}
	c.Accounts["lab"] = g
	writeConfig(t, root, c)
	if mode, err := s.findSharing(ctx, root, "lab", "demo", binding); !errors.Is(err, ErrBinding) || mode != "" {
		t.Fatalf("file-sharing change accepted stale approval: %q, %v", mode, err)
	}
	list, err = s.list(ctx, root)
	if err != nil || len(list) != 1 || len(list[0].FileSharing) != 1 || list[0].FileSharing["demo"] != "selected" {
		t.Fatalf("configured live sharing modes: %+v, %v", list, err)
	}
	binding = list[0].Binding
	if mode, err := s.findSharing(ctx, root, "lab", "demo", binding); err != nil || mode != "selected" {
		t.Fatalf("configured bound mode: %q, %v", mode, err)
	}
	t.Setenv("TUKTUK_PROFILE", "restricted")
	if mode, err := s.findSharing(ctx, root, "lab", "demo", binding); !errors.Is(err, ErrDisabled) || mode != "" {
		t.Fatalf("restricted deployment has sharing mode: %q, %v", mode, err)
	}
	list, err = s.list(ctx, root)
	if err != nil || len(list) != 1 || list[0].LocalFind || list[0].FileSharing != nil {
		t.Fatalf("restricted discovery exposes sharing modes: %+v, %v", list, err)
	}
}

func findCallID(mode string) string {
	if mode == "anthropic" {
		return "toolu_1"
	}
	return "call_1"
}

func isFindCall(out TextOutput, id, args string) bool {
	return out.Text == "" && out.Call != nil &&
		*out.Call == (agent.Observation{Tool: "find_path", CallID: id, Input: args})
}

func assertFindHistory(t *testing.T, mode string, items []jsontext.Value, input, result string) {
	t.Helper()
	id, args, reply := strconv.Quote(findCallID(mode)), strconv.Quote(input), strconv.Quote(result)
	var want [2]string
	switch mode {
	case "custom":
		want = [2]string{
			`{"role":"assistant","tool_calls":[{"id":` + id + `,"type":"function","function":{"name":"find_path","arguments":` + args + `}}]}`,
			`{"role":"tool","tool_call_id":` + id + `,"content":` + reply + `}`,
		}
	case "anthropic":
		want = [2]string{
			`{"role":"assistant","content":[{"type":"tool_use","id":` + id + `,"name":"find_path","input":` + input + `}]}`,
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":` + id + `,"content":` + reply + `}]}`,
		}
	default:
		want = [2]string{
			`{"type":"function_call","call_id":` + id + `,"name":"find_path","arguments":` + args + `}`,
			`{"type":"function_call_output","call_id":` + id + `,"output":` + reply + `}`,
		}
	}
	for i, actual := range items {
		expected := jsontext.Value(want[i])
		if err := expected.Canonicalize(); err != nil {
			t.Fatal(err)
		}
		if err := actual.Canonicalize(); err != nil || string(actual) != string(expected) {
			t.Fatalf("history[%d] = %s, want %s (%v)", i, actual, expected, err)
		}
	}
}

func TestNativeFindJSON(t *testing.T) {
	calls := &nativeTurn{tools: []string{"find_path"}}
	for _, tc := range []struct {
		name, body, textOnly, wantText, textWithTool, usageField string
		read                                                     func(io.Reader, *nativeTurn, int, *usageSample) (TextOutput, error)
	}{
		{"Responses", findResponseJSON, localTurn, " local greeting\n", strings.Replace(findResponseJSON, `"output":[`, `"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"TOO_LONG"}]},`, 1), "output_tokens", readResponse},
		{"Chat Completions", findCompletionJSON, `{"choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}]}`, "hello", strings.Replace(findCompletionJSON, `"content":null`, `"content":"TOO_LONG"`, 1), "completion_tokens", readCompletion},
		{"Anthropic", findAnthropicJSON, anthropicReply, "one two", strings.Replace(findAnthropicJSON, `"content":[`, `"content":[{"type":"text","text":"TOO_LONG"},`, 1), "output_tokens", readAnthropicMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "call_1"
			if tc.name == "Anthropic" {
				id = "toolu_1"
			}
			if out, err := tc.read(strings.NewReader(tc.body), calls, 5, nil); err != nil || !isFindCall(out, id, findArgs) {
				t.Fatalf("call = %+v, %v", out, err)
			}
			if out, err := tc.read(strings.NewReader(tc.textOnly), calls, 5, nil); err != nil || out != (TextOutput{Text: tc.wantText}) {
				t.Fatalf("text with a tool available = %+v, %v", out, err)
			}
			if out, err := tc.read(strings.NewReader(tc.body), nil, 5, nil); out != (TextOutput{}) || !errors.Is(err, ErrUncertain) {
				t.Fatalf("unsolicited call = %+v, %v", out, err)
			}
			for _, body := range []string{
				strings.Replace(tc.body, `"find_path"`, `"other"`, 1),
				strings.Replace(tc.body, "gummy", "../gummy", 1),
				strings.Replace(tc.body, `"`+tc.usageField+`":5`, `"`+tc.usageField+`":6`, 1),
				strings.Replace(tc.body, `"`+id+`"`, `""`, 1),
				strings.Replace(tc.body, `"`+id+`"`, `"invalid/id"`, 1),
			} {
				if out, err := tc.read(strings.NewReader(body), calls, 5, nil); out != (TextOutput{}) || !errors.Is(err, ErrUncertain) {
					t.Fatalf("invalid call = %+v, %v", out, err)
				}
			}
			body := strings.Replace(tc.textWithTool, "TOO_LONG", strings.Repeat("x", MaxOutputBytes+1), 1)
			if out, err := tc.read(strings.NewReader(body), calls, 5, nil); out != (TextOutput{}) || !errors.Is(err, ErrOutputLimit) {
				t.Fatalf("oversized text alongside a tool call = %+v, %v", out, err)
			}
		})
	}
}

func TestNativeFindStream(t *testing.T) {
	calls := &nativeTurn{tools: []string{"find_path"}}
	for _, tc := range []struct {
		name, body, textOnly, wantText string
		malformed                      []string
		read                           func(context.Context, io.Reader, *nativeTurn, int, func(context.Context, string), *usageSample) (TextOutput, error)
	}{
		{"Responses", findResponseEvents + findResponseTerminal, `data: {"type":"response.output_text.delta","delta":"hello"}` + "\n\n" + `data: {"type":"response.completed"}` + "\n\n", "hello", []string{
			findResponseEvents,
			findResponseEvents + findResponseEvents + findResponseTerminal,
			strings.ReplaceAll(findResponseEvents+findResponseTerminal, `"call_id":"call_1"`, `"call_id":""`),
			strings.Replace(findResponseEvents, `"item_id":"fc_1"`, `"item_id":"different"`, 1) + findResponseTerminal,
			strings.Replace(findResponseEvents, `"status":"completed"`, `"status":"incomplete"`, 1) + findResponseTerminal,
			findResponseEvents + strings.Replace(findResponseTerminal, "gummy", "other", 1),
			findResponseEvents + strings.Replace(findResponseTerminal, `"output_tokens":5`, `"output_tokens":6`, 1),
		}, readStream},
		{"Chat Completions", findCompletionEvents, completionDelta + completionStop + completionDone, "stream", []string{
			strings.TrimSuffix(findCompletionEvents, completionDone),
			strings.Replace(findCompletionEvents, `"index":0`, `"index":1`, 1),
			strings.Replace(findCompletionEvents, `"id":"call_1"`, `"id":"bad/id"`, 1),
			strings.Replace(findCompletionEvents, `"index":0,"function":{"arguments"`, `"index":0,"id":"call_2","function":{"arguments"`, 1),
			strings.Replace(findCompletionEvents, `"finish_reason":"tool_calls"`, `"finish_reason":"stop"`, 1),
			strings.Replace(findCompletionEvents, `"completion_tokens":5`, `"completion_tokens":6`, 1),
		}, readCompletionStream},
		{"Anthropic", findAnthropicEvents, anthropicEvents, "one two", []string{
			strings.Split(findAnthropicEvents, `data: {"type":"message_stop"}`)[0],
			strings.Replace(findAnthropicEvents, `"input":{}`, `"input":`+findArgs, 1),
			strings.Replace(findAnthropicEvents, `"id":"toolu_1"`, `"id":""`, 1),
			strings.Replace(findAnthropicEvents, `"stop_reason":"tool_use"`, `"stop_reason":"end_turn"`, 1),
			strings.Replace(findAnthropicEvents, `"output_tokens":5`, `"output_tokens":6`, 1),
		}, readAnthropicStream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "call_1"
			if tc.name == "Anthropic" {
				id = "toolu_1"
			}
			out, err := tc.read(t.Context(), strings.NewReader(tc.body), calls, 5, nil, nil)
			if err != nil || !isFindCall(out, id, findArgs) {
				t.Fatalf("streamed call = %+v, %v", out, err)
			}
			if out, err := tc.read(t.Context(), strings.NewReader(tc.textOnly), calls, 5, nil, nil); err != nil || out != (TextOutput{Text: tc.wantText}) {
				t.Fatalf("text with a tool available = %+v, %v", out, err)
			}
			if out, err := tc.read(t.Context(), strings.NewReader(tc.body), nil, 5, nil, nil); out != (TextOutput{}) || !errors.Is(err, ErrUncertain) {
				t.Fatalf("unsolicited call = %+v, %v", out, err)
			}
			for _, body := range tc.malformed {
				if out, err := tc.read(t.Context(), strings.NewReader(body), calls, 5, nil, nil); out != (TextOutput{}) || !errors.Is(err, ErrUncertain) {
					t.Fatalf("invalid call = %+v, %v for %s", out, err, body)
				}
			}
		})
	}
	if out, err := readStream(t.Context(), strings.NewReader(findResponseTerminal), calls, 5, nil, nil); err != nil || !isFindCall(out, "call_1", findArgs) {
		t.Fatalf("terminal-only call = %+v, %v", out, err)
	}
}

func TestNativeFindLiteralNameAndSingleCall(t *testing.T) {
	calls := &nativeTurn{tools: []string{"find_path"}}
	for _, args := range []string{
		`{"kind":"folder","name":"gummy","scope":"machine"}`,
		`{"kind":"folder","name":"gummy","name":"other"}`,
		`{"kind":"folder","name":"line\nbreak"}`,
		`{"kind":"folder","name":null}`,
		`{"kind":"directory","name":"gummy"}`,
		`{"kind":"file","name":"name"} {}`,
		findArgs + strings.Repeat(" ", maxNativeArgs),
	} {
		item := `{"type":"function_call","call_id":"call_1","name":"find_path","arguments":` + strconv.Quote(args) + `}`
		body := `{"status":"completed","output":[` + item + `]}`
		if out, err := readResponse(strings.NewReader(body), calls, 0, nil); out != (TextOutput{}) || !errors.Is(err, ErrUncertain) {
			t.Fatalf("malformed arguments accepted: %+v, %v", out, err)
		}
	}
	for _, tc := range []struct {
		name, body string
		read       func(io.Reader, *nativeTurn, int, *usageSample) (TextOutput, error)
	}{
		{"Responses", strings.Replace(findResponseJSON, findResponseItem, findResponseItem+","+findResponseItem, 1), readResponse},
		{"Chat Completions", strings.Replace(findCompletionJSON, findCompletionCall, findCompletionCall+","+findCompletionCall, 1), readCompletion},
		{"Anthropic", strings.Replace(findAnthropicJSON, findAnthropicBlock, findAnthropicBlock+","+findAnthropicBlock, 1), readAnthropicMessage},
	} {
		if out, err := tc.read(strings.NewReader(tc.body), calls, 0, nil); out != (TextOutput{}) || !errors.Is(err, ErrUncertain) {
			t.Fatalf("%s accepted multiple calls: %+v, %v", tc.name, out, err)
		}
	}
	body := strings.Replace(findAnthropicJSON, findArgs, `{"kind":"file","name":"a \"b\""}`, 1)
	if out, err := readAnthropicMessage(strings.NewReader(body), calls, 0, nil); err != nil || !isFindCall(out, "toolu_1", `{"kind":"file","name":"a \"b\""}`) {
		t.Fatalf("literal name serialization = %+v, %v", out, err)
	}
}
