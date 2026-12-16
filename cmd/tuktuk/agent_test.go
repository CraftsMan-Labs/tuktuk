package main

import (
	"strings"
	"testing"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/model"
)

func TestAgentConsentUsesRemainingBudget(t *testing.T) {
	pending := &engine.ModelPreview{Prompt: "goal\n\x1b[2J", Agent: &agent.Preview{Turn: 2, MaxTurns: 4, Tools: []string{"calculate"}}}
	for _, input := range []string{"yes\n", "yes 4\n", "yes 3\n"} {
		var out strings.Builder
		err := confirmModel(strings.NewReader(input), &out, "run", "child", pending, model.Account{Mode: "api"})
		if (err == nil) != (input == "yes 3\n") || strings.Contains(out.String(), "\x1b") {
			t.Fatal(input, err, out.String())
		}
		for _, want := range []string{"2 of 4", "calculate", "up to 3", "API billing"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("missing %q in preview", want)
			}
		}
	}
}
