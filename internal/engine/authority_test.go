package engine

import (
	"errors"
	"testing"
	"time"

	"tuktuk/internal/connector"
	"tuktuk/internal/policy"
)

func TestConnectorCeilingBlocksIntakeButNotReplay(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	now := deadline.Add(-time.Hour)
	root, e := signalEngine(t, &now)
	workflow(t, e, "wait", deadline)
	route := intakeRoute()
	first := mustDeliver(t, e, route, intakeStart, "started")
	mustDeliver(t, e, route, intakeCallback, "delivered")
	start, callback := intakeStart, intakeCallback
	start.DeliveryID, callback.ParentID = "second", "second"
	second := mustDeliver(t, e, route, start, "started")

	t.Setenv("TUKTUK_PROFILE", "restricted")
	if _, err := e.Deliver(route, callback); !errors.Is(err, connector.ErrDenied) {
		t.Fatalf("restricted callback was not denied: %v", err)
	}
	start.DeliveryID = "third"
	if _, err := e.Deliver(route, start); !errors.Is(err, connector.ErrDenied) {
		t.Fatalf("restricted start was not denied: %v", err)
	}
	e, err := open(root, e.now)
	if err != nil {
		t.Fatalf("valid historical receipt could not replay: %v", err)
	}
	outcome(t, e, first.RunID, "yes")
	result, _, err := e.Signal(policy.Operator, second.RunID, delivery(second.RunID))
	if err != nil || result != "delivered" {
		t.Fatalf("denied callback consumed the operator's wait: %q, %v", result, err)
	}
	outcome(t, e, second.RunID, "yes")
}
