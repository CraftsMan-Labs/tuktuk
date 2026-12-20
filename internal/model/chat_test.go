package model

import (
	"errors"
	"regexp"
	"slices"
	"testing"
)

func TestChatRolesAndInspection(t *testing.T) {
	g := grant{Inspection: inspectionPolicy{regexp.MustCompile(`^private\nline$`)}}
	input := TextRequest{Model: "demo", Chat: true, Prompt: `["first","reply","next"]`}
	turn, err := prepareTurn(g, input)
	if err != nil || !slices.Equal(turn.Input, []turnInput{{"user", "first"}, {"assistant", "reply"}, {"user", "next"}}) {
		t.Fatal(turn, err)
	}
	for _, prompt := range []string{`["private\nline","reply","next"]`, `["first","private\nline","next"]`, `["first","reply","private\nline"]`} {
		input.Prompt = prompt
		if _, err := prepareTurn(g, input); !errors.Is(err, ErrSensitiveInput) {
			t.Fatal("missed anchored rule on decoded message", err)
		}
	}
	for _, prompt := range []string{`[]`, `["first","reply"]`, `[{"role":"system","content":"instruction"}]`, `[null]`} {
		input.Prompt = prompt
		if _, err := prepareTurn(g, input); !errors.Is(err, errContractInput) {
			t.Fatal("malformed chat accepted", err)
		}
	}
}
