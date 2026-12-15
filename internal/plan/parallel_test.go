package plan

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

const parallelPlan = `{"version":1,"id":"parallel-case","start":"split","steps":[
	{"id":"split","type":"parallel","children":["work","side"],"join":"allSettled","next":"root-wait"},
	{"id":"work","type":"branch","field":"priority","equals":"high","onTrue":"nested","onFalse":"review"},
	{"id":"review","type":"approval","prompt":"Proceed?","onApprove":"nested"},
	{"id":"nested","type":"parallel","children":["inner","noop"],"join":"any","next":"work-wait"},
	{"id":"inner","type":"signal","signal":"done","key":"inner","onSignal":"inner-end"},
	{"id":"inner-end","type":"end"},
	{"id":"noop","type":"end"},
	{"id":"side","type":"signal","signal":"done","key":"side","onSignal":"side-end"},
	{"id":"side-end","type":"end"},
	{"id":"work-wait","type":"signal","signal":"done","key":"work","onSignal":"work-end"},
	{"id":"work-end","type":"end"},
	{"id":"root-wait","type":"signal","signal":"done","key":"root","onSignal":"root-end"},
	{"id":"root-end","type":"end"}
]}`

func TestParallelOwnership(t *testing.T) {
	p, err := Parse([]byte(parallelPlan))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"split": "", "root-wait": "", "root-end": "",
		"work": "work", "review": "work", "nested": "work", "work-wait": "work", "work-end": "work",
		"inner": "inner", "inner-end": "inner", "noop": "noop",
		"side": "side", "side-end": "side",
	}
	if !maps.Equal(p.Owners, want) {
		t.Fatalf("owners = %v, want %v", p.Owners, want)
	}
	if s := p.Steps["split"]; !slices.Equal(s.Children, []string{"work", "side"}) || s.Join != "allSettled" || s.NextStep != "root-wait" {
		t.Fatalf("root fork = %+v", s)
	}
	if s := p.Steps["nested"]; !slices.Equal(s.Children, []string{"inner", "noop"}) || s.Join != "any" || s.NextStep != "work-wait" {
		t.Fatalf("nested fork = %+v", s)
	}
}

func TestParallelScopeValidation(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"root to child", `"onSignal":"root-end"`, `"onSignal":"root-end","until":"2035-01-01T00:00:00Z","onTimeout":"inner-end"`},
		{"child to root", `"onSignal":"side-end"`, `"onSignal":"side-end","until":"2035-01-01T00:00:00Z","onTimeout":"root-end"`},
		{"child to sibling", `"onSignal":"side-end"`, `"onSignal":"side-end","until":"2035-01-01T00:00:00Z","onTimeout":"work-end"`},
		{"nested child to parent", `"onSignal":"inner-end"`, `"onSignal":"inner-end","until":"2035-01-01T00:00:00Z","onTimeout":"work-end"`},
		{"reused child entry", `["inner","noop"]`, `["inner","noop","side"]`},
		{"repeated child entry", `["inner","noop"]`, `["inner","noop","inner"]`},
		{"continuation cycle", `"onSignal":"work-end"`, `"onSignal":"work-end","until":"2035-01-01T00:00:00Z","onTimeout":"nested"`},
		{"spawn cycle", `["inner","noop"]`, `["inner","noop","work"]`},
		{"duplicate signal across scopes", `"key":"inner"`, `"key":"root"`},
		{"unknown child", `["inner","noop"]`, `["inner","noop","missing"]`},
		{"unknown continuation", `"next":"root-wait"`, `"next":"missing"`},
		{"unsupported join", `"allSettled"`, `"all"`},
		{"missing join", `"join":"allSettled",`, ``},
		{"missing continuation", `,"next":"root-wait"`, ``},
		{"foreign field", `"join":"any"`, `"onApprove":null,"join":"any"`},
		{"unknown field", `"join":"any"`, `"unknown":null,"join":"any"`},
		{"null child", `["inner","noop"]`, `["inner",null]`},
		{"unreachable step", `{"id":"root-end","type":"end"}`, `{"id":"root-end","type":"end"},{"id":"orphan","type":"end"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(strings.Replace(parallelPlan, tc.from, tc.to, 1))); err == nil {
				t.Fatal("accepted invalid parallel plan")
			}
		})
	}
	const crossContinuation = `{"version":1,"id":"flow","start":"split","steps":[` +
		`{"id":"split","type":"parallel","children":["left","right"],"join":"any","next":"right"},` +
		`{"id":"left","type":"end"},{"id":"right","type":"end"}]}`
	if _, err := Parse([]byte(crossContinuation)); err == nil {
		t.Fatal("accepted a parallel continuation into one of its children")
	}
}

func TestParallelLimits(t *testing.T) {
	for _, count := range []int{0, 1, 2, 16, 17} {
		var children []string
		steps := []string{`{"id":"end","type":"end"}`}
		for i := range count {
			id := fmt.Sprintf("child-%d", i)
			children = append(children, fmt.Sprintf("%q", id))
			steps = append(steps, fmt.Sprintf(`{"id":%q,"type":"end"}`, id))
		}
		steps = append(steps, `{"id":"split","type":"parallel","children":[`+strings.Join(children, ",")+`],"join":"failFast","next":"end"}`)
		_, err := Parse([]byte(`{"version":1,"id":"flow","start":"split","steps":[` + strings.Join(steps, ",") + `]}`))
		if want := count >= 2 && count <= 16; (err == nil) != want {
			t.Errorf("%d children: Parse error = %v, want success = %v", count, err, want)
		}
	}
	for _, length := range []int{62, 63} {
		id := `"` + strings.Repeat("x", length) + `"`
		doc := strings.ReplaceAll(strings.ReplaceAll(parallelPlan, `"noop"`, id), `"root-end"`, `"`+strings.Repeat("y", 64)+`"`)
		if _, err := Parse([]byte(doc)); (err == nil) != (length == 62) {
			t.Errorf("%d-character child entry: Parse error = %v", length, err)
		}
	}
}

func TestParallelSignalFrom(t *testing.T) {
	p, err := Parse([]byte(parallelPlan))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ from, key, want string }{
		{"split", "root", "root-wait"}, {"split", "work", ""}, {"split", "inner", ""}, {"split", "side", ""},
		{"work", "work", "work-wait"}, {"nested", "work", "work-wait"}, {"nested", "inner", ""},
		{"inner", "inner", "inner"}, {"inner", "work", ""}, {"side", "side", "side"}, {"side", "root", ""},
		{"work-end", "work", ""}, {"unknown", "root", ""},
	} {
		got, ok := p.SignalFrom(tc.from, "done", tc.key)
		if ok != (tc.want != "") || got.ID != tc.want {
			t.Errorf("SignalFrom(%q, done, %q) = (%q, %t), want %q", tc.from, tc.key, got.ID, ok, tc.want)
		}
	}
}
