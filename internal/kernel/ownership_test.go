package kernel

import "testing"

func TestEarlierForkStillOwnsUnfinishedChildren(t *testing.T) {
	var owner, slow Node
	fast := Node{ID: "fast"}
	owner.BeginJoin("any", 2)
	owner.Attach(&slow)
	owner.Attach(&fast)
	fast.Settle(3, "completed")
	if got := owner.Control(false); got != (Decision{Action: Resume, Winner: "fast"}) {
		t.Fatal(got)
	}
	owner.EndJoin()
	owner.BeginJoin("failFast", 2)
	left, right := Node{ID: "left"}, Node{ID: "right"}
	owner.Attach(&left)
	owner.Attach(&right)
	right.Settle(5, "rejected")
	if !slow.Blocked() || !left.Blocked() {
		t.Fatal("owner allowed work after failure but before cleanup")
	}
	if got := owner.Control(false); got != (Decision{Action: Cleanup, Outcome: "rejected", Winner: "right"}) {
		t.Fatal(got)
	}
	owner.EndJoin()
	owner.Complete("rejected", true)
	left.Settle(7, "cancelled")
	if owner.Control(true).Action != Wait || slow.Control(false).Outcome != "cancelled" {
		t.Fatal("cleanup skipped the unfinished child of the earlier fork")
	}
	slow.Settle(8, "cancelled")
	if got := owner.Control(true); got != (Decision{Action: Finish, Outcome: "rejected"}) {
		t.Fatal(got)
	}
}
