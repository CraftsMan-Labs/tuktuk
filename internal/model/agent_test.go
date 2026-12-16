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
	config := fmt.Sprintf(`{"profile":"local","accounts":{"lab":{"mode":"local","url":"%s/v1","models":["demo"],"pii_patterns":["^private\\nfield$","^4551$"]}}}`, server.URL)
	if err := home.Atomic(root, configName, []byte(config)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		goal string
		obs  agent.Observation
	}{
		{"private\nfield", agent.Observation{}},
		{"safe", agent.Observation{Tool: "text_stats", Input: "private\nfield"}},
		{"safe", agent.Observation{Tool: "calculate", Input: "123*37", Result: "4551"}},
	} {
		history := []agent.Observation{tc.obs}
		prompt := agent.TurnPrompt(tc.goal, []string{"text_stats", "calculate"}, history, 2, 3)
		_, err := InferAgent(t.Context(), root, "lab", "demo", prompt, strings.Repeat("a", 64), tc.goal, history)
		if !errors.Is(err, ErrSensitiveInput) {
			t.Fatal(err)
		}
	}
}
