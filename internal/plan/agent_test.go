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
	if step := p.Steps["ask"]; step.MaxTurns != 8 || strings.Join(step.Tools, ",") != "calculate,text_stats" || step.ReviewFinal {
		t.Fatalf("wrong agent defaults: %+v", step)
	}
	reviewed := strings.TrimSuffix(agentStep, "}") + `,"reviewFinal":true}`
	p, err = Parse([]byte(start + reviewed + end))
	if err != nil {
		t.Fatalf("rejected reviewed agent: %v", err)
	}
	if !p.Steps["ask"].ReviewFinal {
		t.Fatal("reviewed agent does not require review")
	}
	const model = `{"id":"ask","type":"model","account":"lab","model":"demo","prompt":"goal","next":"done","reviewFinal":true}`
	if _, err := Parse([]byte(start + model + end)); err == nil {
		t.Fatal("accepted reviewFinal on a non-agent step")
	}
	coding := strings.Replace(agentStep, `"text_stats"`, `"read_file","search","go_diagnostics","edit_file","run_check"`, 1)
	if _, err := Parse([]byte(start + coding + end)); err != nil {
		t.Fatalf("mixed workspace and pure tools: %v", err)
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
		{"duplicate workspace tool", `"text_stats"`, `"search","read_file","search"`},
		{"unknown", `"calculate"`, `"network"`},
		{"no turns", `,"maxTurns":8`, ""},
		{"low turns", `"maxTurns":8`, `"maxTurns":1`},
		{"high turns", `"maxTurns":8`, `"maxTurns":9`},
		{"fractional turns", `"maxTurns":8`, `"maxTurns":2.5`},
		{"wrong variant", `"maxTurns":8`, `"children":null`},
		{"extra null", `"next":`, `"action":null,"next":`},
		{"false review", `"next":`, `"reviewFinal":false,"next":`},
		{"null review", `"next":`, `"reviewFinal":null,"next":`},
		{"string review", `"next":`, `"reviewFinal":"true","next":`},
		{"numeric review", `"next":`, `"reviewFinal":1,"next":`},
		{"duplicate review", `"next":`, `"reviewFinal":true,"reviewFinal":true,"next":`},
		{"review substitutes for required member", `"maxTurns":8`, `"reviewFinal":true`},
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

func TestNativeChatAgentPlan(t *testing.T) {
	const start = `{"version":1,"id":"chat","start":"ask","steps":[`
	const end = `,{"type":"end","id":"done"}]}`
	const step = `{"id":"ask","type":"agent","chat":true,"account":"lab","model":"demo","prompt":"[\"locate notes\"]","tools":["calculate","find_path","find"],"maxTurns":4,"next":"done"}`
	p, err := Parse([]byte(start + step + end))
	if err != nil || !p.Steps["ask"].Chat {
		t.Fatalf("native plan did not pin chat: %+v, %v", p, err)
	}
	for _, tc := range []struct{ name, old, replacement string }{
		{"private find without chat", `"chat":true,`, ""},
		{"plain prompt", `"[\"locate notes\"]"`, `"locate notes"`},
		{"write tool", `"calculate"`, `"edit_file"`},
		{"checker", `"calculate"`, `"run_check"`},
		{"final review", `"chat":true`, `"chat":true,"reviewFinal":true`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(start + strings.Replace(step, tc.old, tc.replacement, 1) + end)); err == nil {
				t.Fatal("accepted wrong native plan variant")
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
