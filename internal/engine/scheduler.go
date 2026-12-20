package engine

import (
	"sync"
	"time"

	"tuktuk/internal/plan"
)

const maxWorkers = maxActiveWork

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
	return e.commandView(r, r.fault)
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
	if r.fault != nil || r.tasks[0].Terminal != 0 {
		return
	}
	r.draining = make(chan struct{})
	for r.fault == nil && e.life.ctx.Err() == nil {
		if r.legacyRejected {
			// Only legacy rejection needs this separate record.
			t := transition{StepID: r.tasks[0].StepID}
			event, err := r.history.Append(e.root, r.ID, "run.rejected", t)
			if err == nil {
				err = r.apply(event, t)
			}
			r.notify(err)
			r.mu.Unlock()
			r.mu.Lock()
			continue
		}
		if e.expireLocked(r) {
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
	if r.modelBudgetExhausted() {
		for _, t := range r.tasks {
			if r.attemptsExhausted(t) {
				return r.budgetFailure(t), true
			}
		}
	}
	for _, t := range r.tasks {
		if (t.State != "pending" && t.State != "sleeping") || t.Blocked() {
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
		if t.State != "pending" || t.Blocked() {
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
		r.mu.Lock()
		if _, ok := e.taskWorkLocked(r, w.task); !ok {
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()
		next, err := w.step.Next(r.input)
		r.mu.Lock()
		defer r.mu.Unlock()
		e.finishTaskWorkLocked(r, w.task)
		if r.fault == nil && e.life.ctx.Err() == nil && w.task.Checkpoint == w.from && !w.task.Blocked() {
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

// Only the live drain dispatches adapter work. Resolve outstanding intents
// before claiming new effects; replay validates the facts without invoking I/O.
func (e *Engine) dispatchOne(r *run) bool {
	for _, t := range r.tasks {
		switch t.Phase {
		case "effect":
			s := t.approvedStep(r.plan.Steps[t.StepID])
			if ctx, ok := e.taskWorkLocked(r, t); ok {
				e.dispatchLocked(ctx, r, t, s)
				e.finishTaskWorkLocked(r, t)
			} else if t.Blocked() {
				e.commit(r, t.effectResult(s, false))
			}
			return true
		case "apply":
			e.applyWorkspaceLocked(r, t, r.plan.Steps[t.StepID])
			return true
		case "find_apply":
			e.applyFindLocked(r, t, r.plan.Steps[t.StepID])
			return true
		case "infer":
			s := r.plan.Steps[t.StepID]
			if s.Type == "agent" {
				e.dispatchAgentLocked(r, t, s)
			} else {
				e.dispatchModelLocked(r, t, s)
			}
			return true
		case "agent":
			if !t.Blocked() {
				e.commit(r, r.nextAgent(t, r.plan.Steps[t.StepID]))
				return true
			}
		case "model":
			if t.model.agent != nil && !t.Blocked() && t.model.agent.promptTooLarge() {
				e.commit(r, t.agentFailure(r.plan.Steps[t.StepID], "agent.failed", agentPromptLimit, false))
				return true
			}
		}
	}
	return e.claimEffect(r)
}
