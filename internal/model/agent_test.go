package model

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tuktuk/internal/agent"
	"tuktuk/internal/home"
)

func TestAgentInspectionBeforeDiscovery(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "restricted")
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("provider contacted for blocked input")
	}))
	defer server.Close()
	root := testRoot(t)
	config := fmt.Sprintf(`{"profile":"local","accounts":{"lab":{"mode":"local","url":"%s/v1","models":["demo"],"pii_patterns":["^private\\nfield$","^4551$","\"goal\":\"assembled\""]}}}`, server.URL)
	if err := home.Atomic(root, configName, []byte(config)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		goal string
		obs  agent.Observation
	}{
		{"goal", "private\nfield", agent.Observation{}},
		{"tool input", "safe", agent.Observation{Tool: "text_stats", Input: "private\nfield"}},
		{"tool result", "safe", agent.Observation{Tool: "calculate", Input: "123*37", Result: "4551"}},
		{"draft", "safe", agent.Observation{Tool: "answer", Input: "private\nfield", Result: "not accepted", Feedback: "Try again."}},
		{"feedback", "safe", agent.Observation{Tool: "answer", Input: "original draft", Result: "not accepted", Feedback: "private\nfield"}},
		{"assembled prompt", "assembled", agent.Observation{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := []agent.Observation{tc.obs}
			tools := []string{"text_stats", "calculate"}
			prompt := agent.TurnPrompt(tc.goal, tools, history, 2, 3)
			out, err := InferAgent(t.Context(), root, "lab", "demo", prompt, strings.Repeat("a", 64), tc.goal, history, tools, "")
			if out != "" || !errors.Is(err, ErrSensitiveInput) || strings.Contains(err.Error(), "private") {
				t.Fatalf("sensitive input was not privately blocked: %q, %v", out, err)
			}
		})
	}
}
