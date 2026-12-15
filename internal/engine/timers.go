package engine

import (
	"context"
	"time"
)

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
	timer := time.NewTimer(0)
	defer timer.Stop()
	for ctx.Err() == nil {
		select {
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
		for _, t := range r.tasks {
			if r.fault != nil || t.State != "sleeping" || r.blocked(t) {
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
