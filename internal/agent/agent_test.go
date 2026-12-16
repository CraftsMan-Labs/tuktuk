package agent

import (
	"errors"
	"strings"
	"testing"
)

func TestCalculate(t *testing.T) {
	for input, want := range map[string]string{
		"2 + 3*4":                 "14",
		"(2 + 3)*4":               "20",
		"17 / 3 / 2":              "2",
		"-7 / 2":                  "-3",
		"-7 % 2":                  "-1",
		"-(+2) + +003":            "1",
		"-9223372036854775808":    "-9223372036854775808",
		"-9223372036854775808%-1": "0",
	} {
		t.Run(input, func(t *testing.T) {
			got, err := Observe("calculate", input, []string{"calculate"})
			if err != nil || got == nil || got.Result != want {
				t.Fatalf("got %v, %v; want %s", got, err, want)
			}
		})
	}
	for _, input := range []string{"", "1+", "1 2", "1\x00", "2*(3", "1<<2", "0x1", "1.0", "1/*2*/", "1/0", "1%0", "9223372036854775808", "9223372036854775807+1-1", "3037000500*3037000500", "-9223372036854775808-1", "-9223372036854775808/-1", "--9223372036854775808"} {
		t.Run(input, func(t *testing.T) {
			if got, err := Observe("calculate", input, []string{"calculate"}); got != nil || err == nil {
				t.Fatalf("accepted invalid expression: %v", got)
			}
		})
	}
}

func TestParseAgentReply(t *testing.T) {
	tools := []string{"text_stats"}
	if final, observation, err := Parse(`{"final":" Answer. "}`, tools); final != " Answer. " || observation != nil || err != nil {
		t.Fatalf("final=%q observation=%+v err=%v", final, observation, err)
	}
	input := "e\u0301\u2003世界\nx\n"
	reply := `{"tool":"text_stats","input":"e\u0301\u2003世界\nx\n"}`
	want := Observation{Tool: "text_stats", Input: input, Result: `{"bytes":15,"runes":8,"words":3,"lines":2}`}
	if final, observation, err := Parse(reply, tools); final != "" || err != nil || *observation != want {
		t.Fatalf("final=%q observation=%+v err=%v; want %+v", final, observation, err, want)
	}
	for _, invalid := range []string{
		`{"final":"ok","final":"other"}`, `{"final":"ok","\u0066inal":"other"}`, `{"Final":"ok"}`,
		`{"final":" "}`, `{"final":null}`, `{"final":true}`, `{"final":"ok"}{}`, "```json\n{}\n```", `null`,
		`{"final":"ok","tool":"text_stats"}`, `{"final":"ok","reason":"hidden"}`, `{"tool":"text_stats","input":null}`,
		`{"tool":"text_stats","input":[],"final":"ok"}`, `{"tool":"text_stats","input":"\ud800"}`,
	} {
		if final, observation, err := Parse(invalid, tools); final != "" || observation != nil || err == nil {
			t.Errorf("accepted invalid reply %q", invalid)
		}
	}
	if _, _, err := Parse(`{"tool":"calculate","input":"2+3"}`, tools); !errors.Is(err, ErrToolNotAllowed) {
		t.Fatalf("ungranted tool: %v", err)
	}
	if _, _, err := Parse(`{"tool":"unknown","input":""}`, []string{"unknown"}); !errors.Is(err, ErrToolNotAllowed) {
		t.Fatalf("unknown tool: %v", err)
	}
}

func TestToolInputByteLimit(t *testing.T) {
	tools := []string{"text_stats"}
	parse := func(n int) (*Observation, error) {
		_, observation, err := Parse(`{"tool":"text_stats","input":"`+strings.Repeat(`\u00e9`, n)+`"}`, tools)
		return observation, err
	}
	if got, err := parse(MaxInputBytes / 2); err != nil || got.Result != `{"bytes":512,"runes":256,"words":1,"lines":1}` {
		t.Fatalf("boundary: %v, %v", got, err)
	}
	if got, err := parse(MaxInputBytes/2 + 1); got != nil || err == nil {
		t.Fatalf("accepted oversized input: %v", got)
	}
}

func TestPromptEscapingAndToolDescriptions(t *testing.T) {
	history := []Observation{{Tool: "text_stats", Input: "\x00\n\"", Result: `{"bytes":3}`}}
	prompt := TurnPrompt("g\ngoal", []string{"text_stats"}, history, 2, 3)
	for _, fragment := range []string{`"goal":"g\ngoal"`, `"input":"\u0000\n\""`, `"result":"{\"bytes\":3}"`, "text_stats:", `{"final":"answer"}`} {
		if !strings.Contains(prompt, fragment) {
			t.Errorf("prompt missing %q: %s", fragment, prompt)
		}
	}
	if strings.Contains(prompt, "calculate:") {
		t.Fatal("prompt advertises ungranted tool")
	}
	prompt = TurnPrompt("goal", []string{"calculate"}, nil, 1, 3)
	if !strings.Contains(prompt, "calculate:") || strings.Contains(prompt, "text_stats:") {
		t.Fatal("prompt advertises incorrect calculation tools")
	}
	history = nil
	for range MaxTurns - 1 {
		history = append(history, Observation{Tool: "text_stats", Input: strings.Repeat("\x00", MaxInputBytes)})
	}
	if got := len(TurnPrompt("goal", []string{"text_stats"}, history, MaxTurns, MaxTurns)); got <= MaxPromptBytes {
		t.Fatalf("prompt byte count did not account for escaped history: %d", got)
	}
}

func TestTurnPromptFinalTurn(t *testing.T) {
	tools := []string{"calculate"}
	history := []Observation{{Tool: "calculate", Input: "2+2", Result: "4"}}
	first := TurnPrompt("goal", tools, nil, 1, 2)
	last := TurnPrompt("goal", tools, history, 2, 2)
	if !strings.Contains(first, "Turn 1 of 2.") || !strings.Contains(first, `{"tool":"name","input":"text"}`) {
		t.Fatalf("incorrect first-turn protocol: %s", first)
	}
	if !strings.Contains(last, "Turn 2 of 2.") || !strings.Contains(last, "Do not request tools") ||
		!strings.Contains(last, `{"final":"answer"}`) || !strings.Contains(last, `"result":"4"`) ||
		strings.Contains(last, `{"tool":"name","input":"text"}`) {
		t.Fatalf("incorrect final-turn protocol: %s", last)
	}
}
