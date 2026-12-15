package engine

import (
	"errors"
	"sync"
	"testing"
	"tuktuk/internal/policy"
)

func TestBoundDecision(t *testing.T) {
	root, e := setup(t)
	c := Start{"route", []byte(`{"priority":"high"}`), "initial"}
	if policy.Check(policy.Operator, "run:delete", "route").Allowed {
		t.Fatal("unknown operation allowed")
	}
	if _, err := e.Start("", c); !errors.Is(err, policy.ErrDenied) {
		t.Fatal(err)
	}
	v, err := e.Start(policy.Operator, c)
	if err != nil {
		t.Fatal(err)
	}
	d := Decision{v.ID, "review", 3, "approve", "cmd"}
	if _, err := e.Decide("guest", v.ID, d); !errors.Is(err, policy.ErrDenied) {
		t.Fatal(err)
	}
	for _, bad := range []Decision{{"other", "review", 3, "approve", "cmd"}, {v.ID, "other", 3, "approve", "cmd"}, {v.ID, "review", 2, "approve", "cmd"}} {
		if _, err := e.Decide(policy.Operator, v.ID, bad); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
	}
	tail, changed, err := e.Snapshot(v.ID, 3)
	if err != nil || len(tail.Events) != 0 {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, err := e.Decide(policy.Operator, v.ID, d)
			if err != nil && !errors.Is(err, ErrConflict) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	select {
	case <-changed:
	default:
		t.Fatal("subscriber missed decision")
	}
	e, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	tail, _, err = e.Snapshot(v.ID, 3)
	if err != nil || tail.Status != "completed" || len(tail.Events) != 2 || tail.Events[0].Type != "task.transition" || tail.Task.State != "completed" {
		t.Fatal(tail, err)
	}
	if _, err = e.Decide(policy.Operator, v.ID, d); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}
