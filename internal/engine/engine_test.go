package engine

import (
	"errors"
	"os"
	"testing"
	"tuktuk/internal/home"
)

const route = `{"version":1,"id":"route","start":"check","steps":[{"id":"check","type":"branch","field":"priority","equals":"high","onTrue":"review","onFalse":"done"},{"id":"review","type":"approval","prompt":"Proceed?","onApprove":"done"},{"id":"done","type":"end"}]}`

func setup(t *testing.T) (*os.Root, *Engine) {
	t.Helper()
	root, err := home.Open(t.TempDir() + "/home")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	e, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := home.Atomic(root, "workflows/route.json", []byte(route)); err != nil {
		t.Fatal(err)
	}
	return root, e
}

func TestRestart(t *testing.T) {
	root, e := setup(t)
	for id, tc := range map[string]struct{ input, status string }{"high": {`{"priority":"high"}`, "pending"}, "low": {`{"priority":"low"}`, "completed"}, "absent": {"{}", "failed"}} {
		v, err := e.start("operator", "route", id, []byte(tc.input))
		if err != nil || v.Status != tc.status {
			t.Fatalf("%s: %s %v", id, v.Status, err)
		}
	}
	if err := root.Remove("workflows/route.json"); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	v, err := restarted.start("operator", "route", "high", []byte(`{ "priority": "high" }`))
	if err != nil {
		t.Fatal(err)
	}
	if len(restarted.List()) != 3 || v.ID != e.starts[command{"operator", "high"}].ID || v.Status != "pending" || len(v.Events) != 3 || v.Approval == nil || v.Approval.ApprovalSeq != 3 {
		t.Fatalf("unexpected replay: %+v", v)
	}
	if _, err := restarted.start("operator", "route", "high", []byte(`{}`)); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}
