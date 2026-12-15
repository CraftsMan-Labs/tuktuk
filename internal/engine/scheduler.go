package engine

import (
	"sync"
	"time"

	"tuktuk/internal/plan"
	"tuktuk/internal/store"
)

const maxWorkers = 4

type claim struct {
	task *task
	from Checkpoint
	step plan.Step
}

// One caller owns the drain. Other commands may commit while pure work is in
// flight; their callers join the drain instead of spawning another worker pool.
func (e *Engine) advance(r *run) (View, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e.drainLocked(r)
	return r.view(0), r.fault
}

func (e *Engine) settle(r *run) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	e.drainLocked(r)
	return r.fault
}

func (e *Engine) drainLocked(r *run) {
	for r.draining != nil {
		done := r.draining
		r.mu.Unlock()
		<-done
		r.mu.Lock()
	}
	if r.fault != nil || r.tasks[0].terminal != 0 {
		return
	}
	r.draining = make(chan struct{})
	for r.fault == nil {
		if r.legacyRejected {
			// Only legacy rejection needs this separate record.
			t := transition{StepID: r.tasks[0].StepID}
			event, err := store.Append(e.root, r.ID, r.events, "run.rejected", t)
			if err == nil {
				err = r.apply(event, t)
			}
			r.notify(err)
			r.mu.Unlock()
			r.mu.Lock()
			continue
		}
		if c, ok := e.ready(r); ok {
			e.commit(r, c)
			r.mu.Unlock()
			r.mu.Lock()
			continue
		}
		var batch [maxWorkers]claim
		n := r.claimBranches(&batch)
		if n == 0 {
			if e.dispatchOne(r) {
				r.mu.Unlock()
				r.mu.Lock()
				continue
			}
			break
		}
		r.mu.Unlock()
		e.computeBatch(r, batch[:n])
		r.mu.Lock()
	}
	close(r.draining)
	r.draining = nil
}

// Control work has priority over the pure phase that the next claim would run.
func (e *Engine) ready(r *run) (change, bool) {
	for _, t := range r.tasks {
		if c, ok := r.control(t); ok {
			return c, true
		}
	}
	for _, t := range r.tasks {
		if (t.State != "pending" && t.State != "sleeping") || r.blocked(t) {
			continue
		}
		var expiredAt *time.Time
		if s := r.plan.Steps[t.StepID]; s.Until != nil {
			now := e.now().UTC()
			if expired(s, now) {
				expiredAt = &now
			}
		}
		if c, ok := r.execute(t, expiredAt); ok {
			return c, true
		}
	}
	return change{}, false
}

func (r *run) claimBranches(batch *[maxWorkers]claim) int {
	n := 0
	for _, t := range r.tasks {
		if t.State != "pending" || r.blocked(t) {
			continue
		}
		s := r.plan.Steps[t.StepID]
		if s.Type != "branch" {
			continue
		}
		batch[n] = claim{t, t.Checkpoint, s}
		n++
		if n == len(batch) {
			break
		}
	}
	return n
}

func (e *Engine) computeBatch(r *run, batch []claim) {
	compute := func(w claim) {
		next, err := w.step.Next(r.input)
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.fault == nil && w.task.Checkpoint == w.from && !r.blocked(w.task) {
			e.commit(r, w.task.branch(next, err))
		}
	}
	if len(batch) == 1 {
		compute(batch[0])
		return
	}
	var workers sync.WaitGroup
	for _, w := range batch[1:] {
		workers.Go(func() { compute(w) })
	}
	compute(batch[0])
	workers.Wait()
}
