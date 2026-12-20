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

func TestAgentModelConsentDisclosesReviewScope(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reviewFinal bool
		feedback    string
	}{
		{name: "legacy"},
		{name: "reviewed answers", reviewFinal: true},
		{name: "answer revision", reviewFinal: true, feedback: "first feedback"},
		{name: "workspace revision", feedback: "second feedback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pending := &engine.ModelPreview{Agent: &agent.Preview{
				Turn: 2, MaxTurns: 3, ReviewFinal: tc.reviewFinal,
				History: []agent.Observation{{Feedback: tc.feedback}},
			}}
			var out strings.Builder
			err := confirmModel(strings.NewReader("yes 2\n"), &out, "run", "child", pending, model.Account{Mode: "local"})
			if err != nil {
				t.Fatal(err)
			}
			shown := out.String()
			if got := strings.Contains(shown, "pause as drafts for review before the workflow continues"); got != tc.reviewFinal {
				t.Errorf("final-review disclosure: got %t, want %t", got, tc.reviewFinal)
			}
			if got := strings.Contains(shown, "review feedback in the history to this provider"); got != (tc.feedback != "") {
				t.Errorf("feedback disclosure: got %t, want %t", got, tc.feedback != "")
			}
		})
	}
}

func TestAgentModelConsentKeepsLocalFindPrivate(t *testing.T) {
	pending := &engine.ModelPreview{Agent: &agent.Preview{
		Turn: 1, MaxTurns: 4, Tools: []string{"find_path", "calculate"},
	}}
	var out strings.Builder
	if err := confirmModel(strings.NewReader("yes 4\n"), &out, "run", "child", pending, model.Account{Mode: "local"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Local Find requires separate approval",
		"Only its status returns to this provider, not matching paths or search scope",
		"Other tool inputs and results return to this provider",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q: %s", want, &out)
		}
	}
}
