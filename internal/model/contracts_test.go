package model

import (
	"context"
	"errors"
	"math"
	"net/http"
	"os"
	"strings"
	"testing"

	"tuktuk/internal/agent"
)

func TestRecordScoreThroughContractDispatch(t *testing.T) {
	// A fixture only: no provider, credentials, config, files or network.
	type record struct{ Passed, Total int }
	type score struct{ Fraction float64 }
	id := contractID{"record-score", 1}
	calls := 0
	registered := adapters{
		id: bindAdapter(
			func(r record) error {
				if r.Total <= 0 || r.Passed < 0 || r.Passed > r.Total {
					return errContractInput
				}
				return nil
			},
			func(_ service, _ context.Context, _ *os.Root, r record) (score, error) {
				calls++
				if r.Total == 1 {
					return score{Fraction: math.NaN()}, nil
				}
				return score{Fraction: float64(r.Passed) / float64(r.Total)}, nil
			},
			func(s score) error {
				if math.IsNaN(s.Fraction) || s.Fraction < 0 || s.Fraction > 1 {
					return errContractOutput
				}
				return nil
			},
		),
	}
	for _, tc := range []struct {
		name  string
		key   contractID
		input any
		err   error
	}{
		{"unknown kind", contractID{"unknown", 1}, record{3, 4}, errContract},
		{"wrong version", contractID{"record-score", 2}, record{3, 4}, errContract},
		{"wrong type", id, TextRequest{Prompt: "not a record"}, errContractInput},
		{"invalid record", id, record{1, 0}, errContractInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if out, err := registered.invoke(t.Context(), service{}, nil, tc.key, tc.input); !errors.Is(err, tc.err) || out != nil || calls != 0 {
				t.Fatalf("invalid request: %v, %v (adapter calls: %d)", out, err, calls)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if out, err := registered.invoke(ctx, service{}, nil, id, record{3, 4}); !errors.Is(err, ErrUnavailable) || out != nil || calls != 0 {
		t.Fatalf("canceled request: %v, %v (adapter calls: %d)", out, err, calls)
	}
	if out, err := registered.invoke(t.Context(), service{}, nil, id, record{3, 4}); out != (score{Fraction: 0.75}) || err != nil {
		t.Fatalf("score: %v, %v", out, err)
	}
	if out, err := registered.invoke(t.Context(), service{}, nil, id, record{1, 1}); !errors.Is(err, errContractOutput) || out != nil {
		t.Fatalf("invalid score escaped dispatch: %v, %v", out, err)
	}
	if out, err := builtInAdapters.invoke(t.Context(), service{}, nil, id, record{3, 4}); !errors.Is(err, errContract) || out != nil {
		t.Fatalf("test-only contract enabled in production dispatch: %v, %v", out, err)
	}
}

func TestTextContractRejectsInvalidRequestsBeforeDiscovery(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root := testRoot(t)
	writeConfig(t, root, config{Accounts: map[string]grant{
		"lab": {Mode: "local", URL: "http://127.0.0.1:1234/v1", Models: []string{"demo"}},
	}})
	s := service{transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid request reached a provider")
		return nil, nil
	})}
	for _, tc := range []struct {
		name, prompt string
		agent        *AgentContext
		inspect      bool
		err          error
	}{
		{"blank", " \n", nil, false, errContractInput},
		{"invalid UTF-8", "fixture\xff", nil, false, errContractInput},
		{"unregistered tool", "fixture", &AgentContext{Goal: "fixture", Tools: []string{"answer"}}, false, ErrNotAllowed},
		{"inspection required", "fixture", nil, true, ErrInspectionRequired},
		{"mismatched history", "fixture", &AgentContext{Goal: "fixture", Tools: []string{"text_stats"},
			History: []agent.Observation{{Tool: "calculate", Input: "1+2", Result: "3"}}}, false, ErrNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := s.infer(t.Context(), root, TextRequest{
				Account: "lab", Model: "demo", Binding: strings.Repeat("a", 64), Prompt: tc.prompt,
				Agent: tc.agent, RequireInspection: tc.inspect,
			})
			if out.Text != "" || !errors.Is(err, tc.err) {
				t.Fatalf("invalid text request: %q, %v", out.Text, err)
			}
		})
	}
}
