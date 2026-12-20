package engine

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"tuktuk/internal/effect"
	"tuktuk/internal/model"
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
	if !operatorCommand(actor, policy.EffectResolve, id) {
		return View{}, policy.ErrDenied
	}
	if !e.beginWork() {
		return View{}, ErrStopping
	}
	defer e.endWork()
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
	if s.Type != "effect" || t.Terminal != 0 {
		return change{}, false
	}
	switch c.Kind {
	case "effect.intent":
		if t.State != "pending" || t.Blocked() {
			return change{}, false
		}
		if c.Effect == nil || c.Effect.CreatedAt.IsZero() || c.Effect.CreatedAt.Location() != time.UTC ||
			!c.Effect.Target.Valid() {
			return change{}, false
		}
		if t.review != nil && c.Effect.Target != t.review.Target {
			return change{}, false
		}
		i := effectIntent(r.ID, t.ID, t.approvedStep(s), c.Effect.Target, c.Effect.CreatedAt)
		return t.effectStart(&i), true
	case "effect.accepted", "effect.uncertain":
		// The write may already have been claimed when a stop was committed.
		if t.Phase == "effect" && t.effect != nil {
			return t.effectResult(s, c.Kind == "effect.accepted"), true
		}
	case "effect.resolved":
		request := ResolveRequest{TaskID: t.ID, IntentSeq: c.IntentSeq, Resolution: c.Resolution, CommandID: c.CommandID}
		if request.valid() && policy.RecordedOperator(c.Actor, policy.EffectResolve) {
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

func (e *Engine) claimEffect(r *run) bool {
	for _, t := range r.tasks {
		if t.State != "pending" || t.Blocked() {
			continue
		}
		s := r.plan.Steps[t.StepID]
		if s.Type != "effect" {
			continue
		}
		_, target, gate := e.currentGrant(s.Action)
		if c, changed := e.effectReviewCheckpoint(r, t, s, target, gate); changed {
			e.commit(r, c)
			return true
		}
		ctx, ok := e.taskWorkLocked(r, t)
		if !ok {
			return true
		}
		// A queued claim does not freeze the grant or its mandatory gate.
		_, target, gate = e.currentGrant(s.Action)
		if c, changed := e.effectReviewCheckpoint(r, t, s, target, gate); changed {
			e.commit(r, c)
		} else {
			s = t.approvedStep(s)
			if model.CheckEffect(e.root, s.Action, target.URL, s.Body) != nil {
				// Never redact a write: the approved digest covers the exact body.
				e.commit(r, t.effectDenied(nil))
			} else if now := e.now(); !r.deadlineDue(now) {
				i := effectIntent(r.ID, t.ID, s, target, now)
				if e.commit(r, t.effectStart(&i)) == nil {
					e.dispatchLocked(ctx, r, t, s)
				}
			}
		}
		e.finishTaskWorkLocked(r, t)
		return true
	}
	return false
}

// Dispatch can block, but neither the run nor the engine is locked during I/O.
// Cancel preserves the checkpoint and Resolve requires reconcile, so commands
// cannot invalidate the claimed intent while this drain is outside the lock.
func (e *Engine) dispatchLocked(ctx context.Context, r *run, t *task, s plan.Step) {
	accepted := false
	if registry, ok := e.authorizedEffect(r, t, s); ok {
		i, recovery := *t.effect, t.recoverEffect
		r.mu.Unlock()
		accepted = registry.Dispatch(ctx, i, s.Body, recovery, e.now, func() bool {
			// An authoritative absence is not permission to resend. The
			// receiver's GET can race revocation or a cancellation.
			r.mu.Lock()
			defer r.mu.Unlock()
			_, ok := e.authorizedEffect(r, t, s)
			return ok
		})
		r.mu.Lock()
	}
	e.expireLocked(r)
	e.commit(r, t.effectResult(s, accepted))
}

func (e *Engine) authorizedEffect(r *run, t *task, s plan.Step) (effect.Registry, bool) {
	if r.fault != nil || t.Blocked() || e.deadlineDue(r) {
		return nil, false
	}
	registry, target, gate := e.currentGrant(s.Action)
	if target != t.effect.Target || !t.matchesGrant(target, gate) {
		return nil, false
	}
	var controls policy.Requirements
	if t.review != nil {
		// The intent follows consent to the exact body inspected by this gate.
		controls = policy.Approval | policy.Inspection
	}
	return registry, r.effectPolicy(t, s, t.effect.Target, target, gate).Permits(controls) &&
		model.CheckEffect(e.root, s.Action, target.URL, s.Body) == nil
}
