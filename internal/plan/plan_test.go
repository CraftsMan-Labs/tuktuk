package plan

import (
	"strings"
	"testing"
	"tuktuk/internal/home"
)

const example = `{"version":1,"id":"route","start":"check","steps":[{"id":"check","type":"branch","field":"priority","equals":null,"onTrue":"review","onFalse":"done"},{"id":"review","type":"approval","prompt":"Proceed?","onApprove":"done"},{"id":"done","type":"end"}]}`

func TestValidation(t *testing.T) {
	for _, pair := range [][2]string{
		{`"version":1`, `"version":2`}, {`"id":"route"`, `"ID":"route"`}, {`"id":"route"`, `"id":"../route"`}, {`"id":"review"`, `"id":"done"`}, {`"onApprove":"done"`, `"onApprove":"check"`}, {`"onTrue":"review"`, `"onTrue":"done"`}, {`"onTrue":"review"`, `"onTrue":"missing"`}, {`"equals":null`, `"equals":[]`}, {`"equals":null,`, ``}, {`"type":"end"`, `"type":"end","prompt":null`}, {`"type":"end"`, `"type":"end","type":"end"`}, {`"prompt"`, `"unknown"`}, {`"type":"end"`, `"type":"approval","prompt":"go","onApprove":"review"`},
	} {
		if _, err := Parse([]byte(strings.Replace(example, pair[0], pair[1], 1))); err == nil {
			t.Errorf("accepted %v", pair)
		}
	}
	if _, err := Parse([]byte(example + strings.Repeat(" ", MaxPlan))); err == nil {
		t.Error("oversized plan")
	}
	for _, in := range []string{"[]", "null", `{"a":1,"a":2}`, "{}" + strings.Repeat(" ", MaxInput)} {
		if _, err := ParseInput([]byte(in)); err == nil {
			t.Error("invalid input accepted")
		}
	}
	if _, err := ParseInput([]byte("{}" + strings.Repeat(" ", MaxInput-2))); err != nil {
		t.Fatal(err)
	}
}

func TestBranches(t *testing.T) {
	for _, c := range []struct{ want, got, next string }{{"null", "null", "review"}, {"null", `"null"`, "done"}, {"true", "1", "done"}, {`"high"`, `"h\u0069gh"`, "review"}, {"9007199254740993", "9007199254740992", "done"}, {"1e2", "100.0", "review"}, {"-0", "0", "review"}, {"3", "[3]", "done"}} {
		p, err := Parse([]byte(strings.Replace(example, "null", c.want, 1)))
		if err != nil {
			t.Fatal(err)
		}
		in, err := ParseInput([]byte(`{"priority":` + c.got + `}`))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := p.Steps[p.Start].Next(in); err != nil || got != c.next {
			t.Errorf("%v: %v %v", c, got, err)
		}
		if _, err := p.Steps[p.Start].Next(Input{}); err == nil {
			t.Error("missing field matched")
		}
	}
}

func TestLoad(t *testing.T) {
	r, err := home.Open(t.TempDir() + "/home")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := home.Dir(r, "workflows"); err != nil {
		t.Fatal(err)
	}
	if err := home.Atomic(r, "workflows/route.json", []byte(example)); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(r, "route"); err != nil {
		t.Fatal(err)
	}
	if err := r.Symlink("route.json", "workflows/alias.json"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"alias", "../route"} {
		if _, err := Load(r, id); err == nil {
			t.Fatal(id)
		}
	}
}
