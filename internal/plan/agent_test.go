package plan

import (
	"strings"
	"testing"

	"tuktuk/internal/agent"
)

const agentStep = `{"id":"ask","type":"agent","account":"lab","model":"local/demo:latest","prompt":"goal","tools":["calculate","text_stats"],"maxTurns":8,"next":"done"}`

func TestAgentPlan(t *testing.T) {
	const start = `{"version":1,"id":"draft","start":"ask","steps":[`
	const end = `,{"type":"end","id":"done"}]}`
	p, err := Parse([]byte(start + agentStep + end))
	if err != nil {
		t.Fatal(err)
	}
	if step := p.Steps["ask"]; step.MaxTurns != 8 || strings.Join(step.Tools, ",") != "calculate,text_stats" {
		t.Fatalf("wrong limits or tools: %+v", step)
	}
	limit := strings.Replace(agentStep, `"goal"`, `"`+strings.Repeat("é", agent.MaxGoalBytes/2)+`"`, 1)
	limit = strings.Replace(limit, `"maxTurns":8`, `"maxTurns":2`, 1)
	limit = strings.Replace(limit, `["calculate","text_stats"]`, `["text_stats"]`, 1)
	if _, err := Parse([]byte(start + limit + end)); err != nil {
		t.Fatalf("rejected valid byte/turn limits: %v", err)
	}
	for _, tc := range []struct{ name, old, new string }{
		{"no tools", `,"tools":["calculate","text_stats"]`, ""},
		{"empty", `["calculate","text_stats"]`, `[]`},
		{"null tools", `["calculate","text_stats"]`, `null`},
		{"duplicate", `"calculate","text_stats"`, `"calculate","calculate"`},
		{"unknown", `"calculate"`, `"network"`},
		{"no turns", `,"maxTurns":8`, ""},
		{"low turns", `"maxTurns":8`, `"maxTurns":1`},
		{"high turns", `"maxTurns":8`, `"maxTurns":9`},
		{"fractional turns", `"maxTurns":8`, `"maxTurns":2.5`},
		{"wrong variant", `"maxTurns":8`, `"children":null`},
		{"extra null", `"next":`, `"action":null,"next":`},
		{"invalid account", `"lab"`, `"http://localhost"`},
		{"invalid model", `"local/demo:latest"`, `"bad name"`},
		{"missing next", `,"next":"done"`, ""},
		{"cycle", `"next":"done"`, `"next":"ask"`},
		{"empty goal", `"goal"`, `" "`},
		{"long goal", `"goal"`, `"` + strings.Repeat("é", agent.MaxGoalBytes/2+1) + `"`},
		{"oversize initial prompt", `"goal"`, `"` + strings.Repeat(`\u0000`, agent.MaxGoalBytes) + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(start + strings.Replace(agentStep, tc.old, tc.new, 1) + end)); err == nil {
				t.Fatal("accepted invalid agent step")
			}
		})
	}
}

func TestAgentPlanParallelScope(t *testing.T) {
	const start = `{"version":1,"id":"draft","start":"fork","steps":[{"id":"fork","type":"parallel","children":["ask","sibling"],"join":"allSettled","next":"joined"},`
	const end = `,{"id":"done","type":"end"},{"id":"sibling","type":"end"},{"id":"joined","type":"end"}]}`
	p, err := Parse([]byte(start + agentStep + end))
	if err != nil {
		t.Fatal(err)
	}
	if p.Owners["ask"] != "ask" || p.Owners["done"] != "ask" {
		t.Fatalf("agent and successor must belong to same child: %v", p.Owners)
	}
	for _, next := range []string{"joined", "sibling"} {
		crossing := strings.Replace(agentStep, `"next":"done"`, `"next":"`+next+`"`, 1)
		if _, err := Parse([]byte(start + crossing + end)); err == nil || strings.Contains(err.Error(), "unreachable") {
			t.Fatalf("expected a task scope failure for %s, got %v", next, err)
		}
	}
}
