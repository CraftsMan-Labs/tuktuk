package engine

import (
	"crypto/sha256"
	"fmt"
	"time"

	"tuktuk/internal/effect"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

type ResolveRequest struct {
	TaskID     string `json:"taskId"`
	IntentSeq  int    `json:"intentSeq"`
	Resolution string `json:"resolution"`
	CommandID  string `json:"commandId"`
}

func (c ResolveRequest) valid() bool {
	return plan.ValidID(c.TaskID) && c.IntentSeq > 0 && plan.ValidID(c.CommandID) &&
		(c.Resolution == "applied" || c.Resolution == "notApplied")
}

func (e *Engine) Resolve(actor, id string, c ResolveRequest) (View, error) {
	if !policy.Check(actor, "effect:resolve", id).Allowed {
		return View{}, policy.ErrDenied
	}
	if !c.valid() {
		return View{}, ErrInvalid
	}
	r := e.lookup(id)
	if r == nil {
		return View{}, ErrMissing
	}
	r.mu.Lock()
	if r.fault != nil {
		err := r.fault
		r.mu.Unlock()
		return View{}, err
	}
	t := r.byID[c.TaskID]
	if t == nil {
		r.mu.Unlock()
		return View{}, ErrMissing
	}
	resolution, ok := r.resolution(t, actor, c)
	if !ok {
		r.mu.Unlock()
		return View{}, ErrConflict
	}
	err := e.commit(r, resolution)
	r.mu.Unlock()
	if err != nil {
		return View{}, err
	}
	return e.advance(r)
}

func effectIntent(runID, taskID string, s plan.Step, target effect.Target, now time.Time) effect.Intent {
	return effect.Intent{
		Action:    s.Action,
		Target:    target,
		Digest:    fmt.Sprintf("%x", sha256.Sum256(s.Body)),
		Key:       fmt.Sprintf("%x", sha256.Sum256([]byte(runID+"\x00"+taskID+"\x00"+s.ID))),
		CreatedAt: now.UTC(),
	}
}

func (t *task) effectStart(i *effect.Intent) change {
	c := t.change("effect.intent", Checkpoint{"waiting", t.StepID, "effect"})
	c.Effect = i
	if t.review != nil {
		c.ApprovalSeq = t.review.ApprovalSeq
	}
	return c
}

func (t *task) effectDenied(gate *effect.Gate) change {
	c := t.finish("failed", "failed")
	c.Error, c.Gate = "effect action not granted", gate
	if gate != nil {
		c.Error = "effect review denied"
	}
	return c
}

func (t *task) effectResult(s plan.Step, accepted bool) change {
	c := t.change("effect.uncertain", Checkpoint{"waiting", s.ID, "reconcile"})
	if accepted {
		c = t.change("effect.accepted", executable(s.NextStep))
	}
	c.Effect, c.IntentSeq = t.effect, t.intentSeq
	return c
}

func (r *run) resolution(t *task, actor string, c ResolveRequest) (change, bool) {
	if t.Phase != "reconcile" || t.effect == nil || t.intentSeq != c.IntentSeq {
		return change{}, false
	}
	if _, used := r.resolutions[command{actor, c.CommandID}]; used {
		return change{}, false
	}
	out := t.finish("effect.resolved", "failed")
	if c.Resolution == "applied" {
		out = t.change("effect.resolved", executable(r.plan.Steps[t.StepID].NextStep))
	}
	out.Effect, out.IntentSeq = t.effect, t.intentSeq
	out.Actor, out.CommandID, out.Resolution = actor, c.CommandID, c.Resolution
	return out, true
}

func (r *run) expectedEffect(t *task, s plan.Step, c change) (change, bool) {
	if s.Type != "effect" || t.terminal != 0 {
		return change{}, false
	}
	switch c.Kind {
	case "effect.intent":
		if t.State != "pending" || r.blocked(t) {
			return change{}, false
		}
		if c.Effect == nil || c.Effect.CreatedAt.IsZero() || c.Effect.CreatedAt.Location() != time.UTC ||
			!c.Effect.Target.Valid() || !policy.Check(policy.Operator, "effect:dispatch", s.Action).Allowed {
			return change{}, false
		}
		if t.review != nil && c.Effect.Target != t.review.Target {
			return change{}, false
		}
		i := effectIntent(r.ID, t.id, t.approvedStep(s), c.Effect.Target, c.Effect.CreatedAt)
		return t.effectStart(&i), true
	case "effect.accepted", "effect.uncertain":
		// The write may already have been claimed when a stop was committed.
		if t.Phase == "effect" && t.effect != nil {
			return t.effectResult(s, c.Kind == "effect.accepted"), true
		}
	case "effect.resolved":
		request := ResolveRequest{TaskID: t.id, IntentSeq: c.IntentSeq, Resolution: c.Resolution, CommandID: c.CommandID}
		if request.valid() && policy.Check(c.Actor, "effect:resolve", r.ID).Allowed {
			return r.resolution(t, c.Actor, request)
		}
	}
	return change{}, false
}

func (t *task) installEffect(seq int, c change) {
	switch c.Kind {
	case "effect.intent":
		t.effect, t.intentSeq = c.Effect, seq
	case "effect.accepted", "effect.resolved":
		t.effect, t.intentSeq = nil, 0
		t.recoverEffect = false
	}
}

// Only the drain can claim an effect. A fresh intent and its claim share a
// locked section, so cancellation either precedes the intent or preserves the
// already claimed work until it can be reconciled.
func (e *Engine) dispatchOne(r *run) bool {
	for _, t := range r.tasks {
		switch t.Phase {
		case "effect":
			e.dispatchLocked(r, t, t.approvedStep(r.plan.Steps[t.StepID]))
			return true
		case "apply":
			e.applyWorkspaceLocked(r, t, r.plan.Steps[t.StepID])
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
			if !r.blocked(t) {
				e.commit(r, r.nextAgent(t, r.plan.Steps[t.StepID]))
				return true
			}
		case "model":
			if t.model.agent != nil && !r.blocked(t) && t.model.agent.promptTooLarge() {
				e.commit(r, t.agentFailure(r.plan.Steps[t.StepID], "agent.failed", agentPromptLimit, false))
				return true
			}
		}
	}
	for _, t := range r.tasks {
		if t.State != "pending" || r.blocked(t) {
			continue
		}
		s := r.plan.Steps[t.StepID]
		if s.Type != "effect" {
			continue
		}
		_, target, gate := e.currentGrant(s.Action)
		if c, changed := r.reviewCheckpoint(t, s, target, gate); changed {
			e.commit(r, c)
			return true
		}
		s = t.approvedStep(s)
		i := effectIntent(r.ID, t.id, s, target, e.now())
		if e.commit(r, t.effectStart(&i)) == nil {
			e.dispatchLocked(r, t, s)
		}
		return true
	}
	return false
}

// Dispatch can block, but neither the run nor the engine is locked during I/O.
// Cancel preserves the checkpoint and Resolve requires reconcile, so commands
// cannot invalidate the claimed intent while this drain is outside the lock.
func (e *Engine) dispatchLocked(r *run, t *task, s plan.Step) {
	accepted := false
	if !r.blocked(t) && policy.Check(policy.Operator, "effect:dispatch", s.Action).Allowed {
		registry, target, gate := e.currentGrant(s.Action)
		// The intent fsync may have raced a grant replacement. Both new and
		// recovered claims need current authorization before any network I/O.
		if target == t.effect.Target && t.matchesGrant(target, gate) {
			i, recovery := *t.effect, t.recoverEffect
			r.mu.Unlock()
			accepted = registry.Dispatch(i, s.Body, recovery, e.now)
			r.mu.Lock()
		}
	}
	e.commit(r, t.effectResult(s, accepted))
}
