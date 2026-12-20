package engine

import (
	"context"
	"time"
)

func (e *Engine) deadlineDue(r *run) bool {
	return r.plan.MaxExecutionSeconds != 0 && r.deadlineDue(e.now())
}

func (r *run) deadlineDue(now time.Time) bool {
	d := r.deadline()
	root := r.tasks[0]
	return !d.IsZero() && !now.Before(d) && !r.legacyRejected && root.Terminal == 0 && !root.Blocked()
}

func (t *task) expiration(at time.Time) change {
	c := t.complete("task.completing", "cancelled")
	c.ExpiredAt = &at
	c.Error = "Run execution deadline reached."
	if t.unresolved() {
		c.To = t.Checkpoint
	}
	return c
}

// I/O can finish while the timer is waiting to join this run's drain. Pin
// the stop before interpreting a late reply or allowing any continuation.
func (e *Engine) expireLocked(r *run) bool {
	if r.plan.MaxExecutionSeconds == 0 {
		return false
	}
	now := e.now().UTC()
	if !r.deadlineDue(now) {
		return false
	}
	e.commit(r, r.tasks[0].expiration(now))
	return true
}

// Wakeups coalesce. The next scan reads the committed state, not a queue of
// stale timeout commands. Sending never blocks while holding a run lock.
func (e *Engine) reschedule() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// RunTimers runs once per serving engine. The caller owns cancellation and join.
func (e *Engine) RunTimers(ctx context.Context) {
	if !e.beginWork() {
		return
	}
	defer e.endWork()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for ctx.Err() == nil {
		select {
		case <-e.life.ctx.Done():
			return
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-e.wake:
		}
		next := e.tick(ctx)
		if next.IsZero() {
			timer.Stop()
		} else {
			timer.Reset(next.Sub(e.now()))
		}
	}
}

func (e *Engine) tick(ctx context.Context) time.Time {
	now := e.now()
	var next time.Time
	var due []*run
	e.mu.RLock()
	for _, r := range e.runs {
		r.mu.Lock()
		dueRun := false
		if d := r.deadline(); !d.IsZero() && r.fault == nil && r.tasks[0].Terminal == 0 && !r.tasks[0].Blocked() {
			if !now.Before(d) {
				dueRun = true
			} else if next.IsZero() || d.Before(next) {
				next = d
			}
		}
		for _, t := range r.tasks {
			if r.fault != nil || t.State != "sleeping" || t.Blocked() {
				continue
			}
			if deadline := r.plan.Steps[t.StepID].Until; deadline != nil {
				if !now.Before(*deadline) {
					dueRun = true
				} else if next.IsZero() || deadline.Before(next) {
					next = *deadline
				}
			}
		}
		if dueRun {
			due = append(due, r)
		}
		r.mu.Unlock()
	}
	e.mu.RUnlock()
	for _, r := range due {
		if ctx.Err() != nil {
			break
		}
		// Recheck under the run lock. A concurrent receipt may already have won.
		// A failed append faults only that run and wakes its subscribers.
		e.settle(r)
	}
	return next
}
