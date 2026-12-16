package plan

import (
	"strings"
	"testing"
)

func TestStaticModelPlan(t *testing.T) {
	const prompt = "  Draft {{input.private}}.  "
	const doc = `{"version":1,"id":"draft","start":"ask","steps":[{"type":"model","id":"ask","account":"lab","model":"local/demo:latest","prompt":"` + prompt + `","next":"done"},{"type":"end","id":"done"}]}`
	p, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Steps["ask"].Prompt; got != prompt {
		t.Fatalf("prompt changed: %q", got)
	}
	for _, tc := range []struct{ name, old, new string }{
		{"tools", `"prompt":`, `"tools":[],"prompt":`},
		{"inputs", `"prompt":`, `"input":null,"prompt":`},
		{"credential", `"prompt":`, `"key":"secret","prompt":`},
		{"account", `"lab"`, `"http://localhost"`},
		{"name", `"local/demo:latest"`, `"bad name"`},
		{"blank", prompt, "   "},
		{"oversize", prompt, strings.Repeat("é", MaxModelPromptBytes/2+1)},
		{"successor", `"next":"done"`, `"next":"ask"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(strings.Replace(doc, tc.old, tc.new, 1))); err == nil {
				t.Fatal("accepted invalid model step")
			}
		})
	}
}
