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
	const prompt = "Could you locate the folder containing my gummy project?"
	for _, tc := range []struct {
		name, profile, mode, prompt, body, media string
		chat, advertised                         bool
	}{
		{"legacy Responses", "", "local", `["` + prompt + `"]`, findResponseJSON, "application/json", true, true},
		{"API Responses", "connected", "api", `["` + prompt + `"]`, findResponseJSON, "application/json", true, true},
		{"ChatGPT Events", "connected", "chatgpt", `["` + prompt + `"]`, findResponseEvents + findResponseTerminal, "text/event-stream", true, true},
		{"ChatGPT JSON", "connected", "chatgpt", `["` + prompt + `"]`, findResponseJSON, "application/json; charset=utf-8", true, true},
		{"Chat Completions", "connected", "custom", `["` + prompt + `"]`, findCompletionJSON, "application/json", true, true},
		{"Anthropic", "connected", "anthropic", `["` + prompt + `"]`, findAnthropicJSON, "application/json", true, true},
		{"restricted chat", "restricted", "local", `["` + prompt + `"]`, findResponseJSON, "application/json", true, false},
		{"workflow", "connected", "local", prompt, findResponseJSON, "application/json", false, false},
		{"old chat intent", "connected", "local", `["` + prompt + `","Previous reply","What is a folder?"]`, findResponseJSON, "application/json", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TUKTUK_PROFILE", tc.profile)
			root := testRoot(t)
			g := grant{Mode: tc.mode, Models: []string{"demo"}}
			switch tc.mode {
			case "local":
				g.URL = "http://127.0.0.1:1234/v1"
				g.Inspection = inspectionPolicy{regexp.MustCompile(`^private$`)}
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
					type tool struct {
						Type        string         `json:"type"`
						Name        string         `json:"name"`
						Parameters  jsontext.Value `json:"parameters"`
						InputSchema jsontext.Value `json:"input_schema"`
						Function    *tool          `json:"function"`
					}
					var request struct {
						Tools []tool `json:"tools"`
					}
					if err := json.UnmarshalRead(req.Body, &request); err != nil {
						t.Fatal(err)
					}
					if !tc.advertised {
						if request.Tools != nil {
							t.Fatal("tool schema sent for an ineligible turn")
						}
					} else {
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
						if decl.Name != "find_path" || len(schema) == 0 {
							t.Fatalf("incorrect tool declaration: %+v", decl)
						}
					}
					res, err := wireResponse(http.StatusOK, tc.body)
					res.Header = http.Header{"Content-Type": {tc.media}}
					return res, err
				}),
			}
			list, err := s.list(t.Context(), root)
			if err != nil || len(list) != 1 || list[0].Status != "ready" {
				t.Fatalf("catalog = %+v, %v", list, err)
			}
			out, err := s.infer(t.Context(), root, TextRequest{Account: "lab", Model: "demo", Binding: list[0].Binding, Prompt: tc.prompt, Chat: tc.chat})
			if posts != 1 || tc.advertised && (err != nil || out.Text != "/find folder gummy") ||
				!tc.advertised && (!errors.Is(err, ErrUncertain) || out.Text != "") {
				t.Fatalf("provider posts = %d, result = %q, %v", posts, out.Text, err)
			}
		})
	}
}

func TestNativeFindJSON(t *testing.T) {
	for _, tc := range []struct {
		name, body, textOnly, wantText, textWithTool, usageField string
		read                                                     func(io.Reader, bool, int, *usageSample) (string, error)
	}{
		{"Responses", findResponseJSON, localTurn, " local greeting\n", strings.Replace(findResponseJSON, `"output":[`, `"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"TOO_LONG"}]},`, 1), "output_tokens", readResponse},
		{"Chat Completions", findCompletionJSON, `{"choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}]}`, "hello", strings.Replace(findCompletionJSON, `"content":null`, `"content":"TOO_LONG"`, 1), "completion_tokens", readCompletion},
		{"Anthropic", findAnthropicJSON, anthropicReply, "one two", strings.Replace(findAnthropicJSON, `"content":[`, `"content":[{"type":"text","text":"TOO_LONG"},`, 1), "output_tokens", readAnthropicMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if out, err := tc.read(strings.NewReader(tc.body), true, 5, nil); err != nil || out != "/find folder gummy" {
				t.Fatalf("proposal = %q, %v", out, err)
			}
			if out, err := tc.read(strings.NewReader(tc.textOnly), true, 5, nil); err != nil || out != tc.wantText {
				t.Fatalf("text with a tool available = %q, %v", out, err)
			}
			if out, err := tc.read(strings.NewReader(tc.body), false, 5, nil); out != "" || !errors.Is(err, ErrUncertain) {
				t.Fatalf("unsolicited call = %q, %v", out, err)
			}
			for _, body := range []string{
				strings.Replace(tc.body, `"find_path"`, `"other"`, 1),
				strings.Replace(tc.body, "gummy", "../gummy", 1),
				strings.Replace(tc.body, `"`+tc.usageField+`":5`, `"`+tc.usageField+`":6`, 1),
			} {
				if out, err := tc.read(strings.NewReader(body), true, 5, nil); out != "" || !errors.Is(err, ErrUncertain) {
					t.Fatalf("invalid call = %q, %v", out, err)
				}
			}
			body := strings.Replace(tc.textWithTool, "TOO_LONG", strings.Repeat("x", MaxOutputBytes+1), 1)
			if out, err := tc.read(strings.NewReader(body), true, 5, nil); out != "" || !errors.Is(err, ErrOutputLimit) {
				t.Fatalf("oversized text alongside a tool call = %q, %v", out, err)
			}
		})
	}
}

func TestNativeFindStream(t *testing.T) {
	for _, tc := range []struct {
		name, body, textOnly, wantText string
		malformed                      []string
		read                           func(context.Context, io.Reader, bool, int, func(context.Context, string), *usageSample) (string, error)
	}{
		{"Responses", findResponseEvents + findResponseTerminal, `data: {"type":"response.output_text.delta","delta":"hello"}` + "\n\n" + `data: {"type":"response.completed"}` + "\n\n", "hello", []string{
			findResponseEvents,
			strings.Replace(findResponseEvents, `"item_id":"fc_1"`, `"item_id":"different"`, 1) + findResponseTerminal,
			strings.Replace(findResponseEvents, `"status":"completed"`, `"status":"incomplete"`, 1) + findResponseTerminal,
			findResponseEvents + strings.Replace(findResponseTerminal, "gummy", "other", 1),
			findResponseEvents + strings.Replace(findResponseTerminal, `"output_tokens":5`, `"output_tokens":6`, 1),
		}, readStream},
		{"Chat Completions", findCompletionEvents, completionDelta + completionStop + completionDone, "stream", []string{
			strings.TrimSuffix(findCompletionEvents, completionDone),
			strings.Replace(findCompletionEvents, `"index":0`, `"index":1`, 1),
			strings.Replace(findCompletionEvents, `"finish_reason":"tool_calls"`, `"finish_reason":"stop"`, 1),
			strings.Replace(findCompletionEvents, `"completion_tokens":5`, `"completion_tokens":6`, 1),
		}, readCompletionStream},
		{"Anthropic", findAnthropicEvents, anthropicEvents, "one two", []string{
			strings.Split(findAnthropicEvents, `data: {"type":"message_stop"}`)[0],
			strings.Replace(findAnthropicEvents, `"input":{}`, `"input":`+findArgs, 1),
			strings.Replace(findAnthropicEvents, `"stop_reason":"tool_use"`, `"stop_reason":"end_turn"`, 1),
			strings.Replace(findAnthropicEvents, `"output_tokens":5`, `"output_tokens":6`, 1),
		}, readAnthropicStream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var deltas strings.Builder
			onDelta := func(_ context.Context, text string) { deltas.WriteString(text) }
			out, err := tc.read(t.Context(), strings.NewReader(tc.body), true, 5, onDelta, nil)
			if err != nil || out != "/find folder gummy" || deltas.String() != "Let me check." {
				t.Fatalf("proposal = %q, deltas = %q, %v", out, deltas.String(), err)
			}
			if out, err := tc.read(t.Context(), strings.NewReader(tc.textOnly), true, 5, nil, nil); err != nil || out != tc.wantText {
				t.Fatalf("text with a tool available = %q, %v", out, err)
			}
			if out, err := tc.read(t.Context(), strings.NewReader(tc.body), false, 5, nil, nil); out != "" || !errors.Is(err, ErrUncertain) {
				t.Fatalf("unsolicited call = %q, %v", out, err)
			}
			for _, body := range tc.malformed {
				if out, err := tc.read(t.Context(), strings.NewReader(body), true, 5, nil, nil); out != "" || !errors.Is(err, ErrUncertain) {
					t.Fatalf("invalid call = %q, %v for %s", out, err, body)
				}
			}
		})
	}
	if out, err := readStream(t.Context(), strings.NewReader(findResponseTerminal), true, 5, nil, nil); err != nil || out != "/find folder gummy" {
		t.Fatalf("terminal-only proposal = %q, %v", out, err)
	}
}

func TestNativeFindLiteralNameAndSingleProposal(t *testing.T) {
	for _, args := range []string{
		`{"kind":"folder","name":"gummy","scope":"machine"}`,
		`{"kind":"folder","name":"gummy","name":"other"}`,
		`{"kind":"folder","name":"line\nbreak"}`,
		`{"kind":"folder","name":null}`,
		`{"kind":"directory","name":"gummy"}`,
		`{"kind":"file","name":"name"} {}`,
		findArgs + strings.Repeat(" ", maxFindArgs),
	} {
		item := `{"type":"function_call","name":"find_path","arguments":` + strconv.Quote(args) + `}`
		body := `{"status":"completed","output":[` + item + `]}`
		if out, err := readResponse(strings.NewReader(body), true, 0, nil); out != "" || !errors.Is(err, ErrUncertain) {
			t.Fatalf("malformed arguments accepted: %q, %v", out, err)
		}
	}
	for _, tc := range []struct {
		name, body string
		read       func(io.Reader, bool, int, *usageSample) (string, error)
	}{
		{"Responses", strings.Replace(findResponseJSON, findResponseItem, findResponseItem+","+findResponseItem, 1), readResponse},
		{"Chat Completions", strings.Replace(findCompletionJSON, findCompletionCall, findCompletionCall+","+findCompletionCall, 1), readCompletion},
		{"Anthropic", strings.Replace(findAnthropicJSON, findAnthropicBlock, findAnthropicBlock+","+findAnthropicBlock, 1), readAnthropicMessage},
	} {
		if out, err := tc.read(strings.NewReader(tc.body), true, 0, nil); out != "" || !errors.Is(err, ErrUncertain) {
			t.Fatalf("%s accepted multiple calls: %q, %v", tc.name, out, err)
		}
	}
	body := strings.Replace(findAnthropicJSON, findArgs, `{"kind":"file","name":"a \"b\""}`, 1)
	if out, err := readAnthropicMessage(strings.NewReader(body), true, 0, nil); err != nil || out != `/find file "a "b""` {
		t.Fatalf("literal name serialization = %q, %v", out, err)
	}
}
