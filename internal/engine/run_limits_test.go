package engine

import (
	"context"
	"testing"
	"time"

	"tuktuk/internal/plan"
)

func TestCommittedOutputReservationSurvivesLaterSiblingIntents(t *testing.T) {
	r := &run{plan: &plan.Plan{MaxOutputTokens: 4113}, modelAttempts: 2}
	if first, second := r.outputTokenCap(1), r.outputTokenCap(2); first != 4096 || second != 17 {
		t.Fatalf("reservations at dispatch = [%d, %d], want [4096, 17]", first, second)
	}
	if got := r.remainingTokens(); got == nil || *got != 0 {
		t.Fatalf("reservations did not exhaust the budget: %v", got)
	}
}

func TestRunDeadlineCancelsActiveAndQueuedWork(t *testing.T) {
	parent, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	e := &Engine{engineState: &engineState{life: newLifecycle(parent), now: func() time.Time { return now }}}
	r := &run{
		Summary: Summary{Created: now.Add(-2*time.Minute + 500*time.Millisecond)},
		plan:    &plan.Plan{MaxExecutionSeconds: 120},
	}
	for range maxActiveWork - 1 {
		e.life.slots <- struct{}{}
	}

	active, queued := &task{}, &task{}
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, ok := e.taskWorkLocked(r, active)
	if !ok {
		t.Fatal("active work did not get the last free slot")
	}
	if _, ok := e.taskWorkLocked(r, queued); ok {
		t.Fatal("queued work was admitted without a free slot")
	}
	<-ctx.Done()
	if ctx.Err() != context.DeadlineExceeded || e.life.ctx.Err() != nil {
		t.Fatalf("deadline did not cancel run work independently of the service: work=%v service=%v", ctx.Err(), e.life.ctx.Err())
	}
	if len(r.activeWork) != 1 || len(e.life.slots) != maxActiveWork {
		t.Fatal("cancelled queue entry retained work or leaked a slot")
	}
	e.finishTaskWorkLocked(r, active)

	now = r.deadline()
	if _, ok := e.taskWorkLocked(r, queued); ok {
		t.Fatal("work was admitted at the exact deadline despite a free slot")
	}
}
