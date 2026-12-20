package engine

import (
	"crypto/sha256"
	"encoding/json/jsontext"
	"errors"
	"fmt"

	"tuktuk/internal/effect"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

// Review identifies one action and the exact bytes the operator may authorize.
// Body is a string so clients can display it without parsing numeric tokens.
type Review struct {
	StepID        string        `json:"stepId"`
	ApprovalSeq   int           `json:"approvalSeq"`
	Action        string        `json:"action"`
	Target        effect.Target `json:"target"`
	Body          string        `json:"body"`
	Digest        string        `json:"digest"`
	PolicyVersion string        `json:"policyVersion"`
	PolicyDigest  string        `json:"policyDigest"`
	AllowEdit     bool          `json:"allowEdit"`
}

type ReviewRequest struct {
	TaskID       string         `json:"taskId"`
	StepID       string         `json:"stepId"`
	ApprovalSeq  int            `json:"approvalSeq"`
	Digest       string         `json:"digest"`
	PolicyDigest string         `json:"policyDigest"`
	Decision     string         `json:"decision"`
	CommandID    string         `json:"commandId"`
	Body         jsontext.Value `json:"body,omitzero"`
}

type reviewState struct {
	Review
	gate        effect.Gate
	replacement jsontext.Value
}

func validDigest(d string) bool {
	if len(d) != sha256.Size*2 {
		return false
	}
	for i := range len(d) {
		if c := d[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validReplacement(body jsontext.Value) bool {
	return len(body) <= plan.MaxInput && body.Kind() == '{' && body.IsValid()
}

func (c ReviewRequest) valid() bool {
	if !plan.ValidID(c.TaskID) || !plan.ValidID(c.StepID) || !plan.ValidID(c.CommandID) || c.ApprovalSeq <= 0 ||
		!validDigest(c.Digest) || !validDigest(c.PolicyDigest) {
		return false
	}
	switch c.Decision {
	case "approve", "reject":
		return len(c.Body) == 0
	case "edit":
		return validReplacement(c.Body)
	default:
		return false
	}
}

func reviewOperation(decision string) policy.Operation {
	if decision == "edit" {
		return policy.EffectEdit
	}
	return policy.EffectReview
}

func (e *Engine) Review(actor, id string, c ReviewRequest) (View, error) {
	if !operatorCommand(actor, reviewOperation(c.Decision), id) {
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
	defer r.mu.Unlock()
	if r.fault != nil {
		return View{}, r.fault
	}
	t := r.byID[c.TaskID]
	if t == nil || t.Phase != "review" || t.Blocked() || t.StepID != c.StepID ||
		t.review.ApprovalSeq != c.ApprovalSeq || t.review.Digest != c.Digest || t.review.PolicyDigest != c.PolicyDigest {
		return View{}, ErrConflict
	}
	s := r.plan.Steps[t.StepID]
	_, target, gate := e.currentGrant(s.Action)
	if refresh, changed := e.effectReviewCheckpoint(r, t, s, target, gate); changed {
		if err := e.commit(r, refresh); err != nil {
			return View{}, err
		}
		if refresh.Kind == "failed" {
			e.drainLocked(r)
		}
		if r.fault != nil {
			return View{}, r.fault
		}
		return e.commandView(r, ErrConflict)
	}
	out, err := r.reviewCommand(t, s, actor, c.CommandID, c.Decision, c.Body)
	if err != nil {
		return View{}, err
	}
	if err := e.commit(r, out); err != nil {
		return View{}, err
	}
	if out.Kind == "review.decided" {
		e.drainLocked(r)
	}
	return e.commandView(r, r.fault)
}

func (e *Engine) currentGrant(action string) (effect.Registry, effect.Target, effect.Gate) {
	registry, gates, err := effect.LoadGrants(e.root)
	if err != nil {
		// A missing, unreadable or malformed grant cannot authorize I/O.
		return nil, effect.Target{}, effect.Gate{}
	}
	return registry, registry[action], gates[action]
}

func (r *run) effectPolicy(t *task, s plan.Step, requested, current effect.Target, gate effect.Gate) policy.Decision {
	scope := r.taskScope(t)
	scope.Destination = current.URL
	scope.EffectReviewRequired = gate.Version != "" || t.review != nil
	ref := scope.TaskRef
	ref.Step = s.ID
	return liveAuthorization(policy.ActingTask(scope), policy.EffectDispatch, policy.EffectTarget{
		TaskRef: ref, Action: s.Action, Destination: requested.URL,
	})
}

func (e *Engine) effectReviewCheckpoint(r *run, t *task, s plan.Step, target effect.Target, gate effect.Gate) (change, bool) {
	if !r.effectPolicy(t, s, target, target, gate).Allowed {
		return t.effectDenied(nil), true
	}
	return r.reviewCheckpoint(t, s, target, gate)
}

func (t *task) matchesGrant(target effect.Target, gate effect.Gate) bool {
	if t.review == nil {
		return gate.Version == ""
	}
	return t.review.Target == target && gate.Version != "" && t.review.PolicyDigest == gate.Digest()
}

func (t *task) approvedStep(s plan.Step) plan.Step {
	if t.review != nil {
		s.Body = []byte(t.review.Body)
	}
	return s
}

func (t *task) reviewBody(s plan.Step, gate effect.Gate) jsontext.Value {
	if gate.AllowEdit && t.review != nil && t.review.replacement != nil {
		return t.review.replacement
	}
	return s.Body
}

func (r *run) proposal(t *task, s plan.Step, target effect.Target, gate effect.Gate, body jsontext.Value) *Review {
	seq := r.history.Len() + 1
	// IDs and validated target fields contain no NULs. The body is last and
	// hashed verbatim, binding identical proposals to distinct runs and reviews.
	h := sha256.New()
	h.Write(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%d\x00%s\x00%s\x00%s\x00%d\x00", r.ID, t.ID, t.StepID, seq,
		s.Action, target.URL, target.Strategy, target.TTLSeconds))
	h.Write(body)
	return &Review{
		StepID: t.StepID, ApprovalSeq: seq, Action: s.Action, Target: target, Body: string(body),
		Digest: fmt.Sprintf("%x", h.Sum(nil)), PolicyVersion: gate.Version, PolicyDigest: gate.Digest(), AllowEdit: gate.AllowEdit,
	}
}

// Choose the next checkpoint before intent or when rechecking a pending
// review. An approved review remains in this state until intent is durable.
func (r *run) reviewCheckpoint(t *task, s plan.Step, target effect.Target, gate effect.Gate) (change, bool) {
	if target.URL == "" || (t.review != nil && gate.Version == "") {
		return t.effectDenied(nil), true
	}
	if t.matchesGrant(target, gate) {
		return change{}, false
	}
	body, err := gate.Apply(t.reviewBody(s, gate))
	if err != nil {
		return t.effectDenied(&gate), true
	}
	kind := "review.requested"
	if t.review != nil {
		kind = "review.invalidated"
	}
	out := t.change(kind, Checkpoint{"waiting", s.ID, "review"})
	out.Review, out.Gate = r.proposal(t, s, target, gate, body), &gate
	return out, true
}

func (e *Engine) refreshReviews(r *run, registry effect.Registry, gates map[string]effect.Gate) error {
	for _, t := range r.tasks {
		if t.review == nil || t.effect != nil || t.Blocked() {
			continue
		}
		s := r.plan.Steps[t.StepID]
		if c, changed := e.effectReviewCheckpoint(r, t, s, registry[s.Action], gates[s.Action]); changed {
			if err := e.commit(r, c); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *run) reviewCommand(t *task, s plan.Step, actor, id, decision string, replacement jsontext.Value) (change, error) {
	if _, used := r.reviewCommands[command{actor, id}]; used {
		return change{}, ErrConflict
	}
	var out change
	switch decision {
	case "edit":
		if !t.review.AllowEdit {
			return change{}, policy.ErrDenied
		}
		body, err := t.review.gate.Apply(replacement)
		if errors.Is(err, effect.ErrDenied) {
			return change{}, policy.ErrDenied
		}
		if err != nil {
			return change{}, ErrInvalid
		}
		out = t.change("review.edited", t.Checkpoint)
		out.Review = r.proposal(t, s, t.review.Target, t.review.gate, body)
		out.ApprovalSeq, out.Body = t.review.ApprovalSeq, replacement
	case "approve":
		out = t.change("review.decided", executable(s.ID))
	case "reject":
		out = t.finish("review.decided", "rejected")
	}
	if decision != "edit" {
		out.Review, out.Decision = &t.review.Review, decision
	}
	out.Actor, out.CommandID = actor, id
	return out, nil
}

func (r *run) expectedReview(t *task, s plan.Step, c change) (change, bool) {
	if s.Type != "effect" || (t.State != "pending" && t.Phase != "review") {
		return change{}, false
	}
	switch c.Kind {
	case "review.requested", "review.invalidated":
		if c.Gate == nil || c.Review == nil || !c.Gate.Valid() || !c.Review.Target.Valid() {
			return change{}, false
		}
		return r.reviewCheckpoint(t, s, c.Review.Target, *c.Gate)
	case "review.edited", "review.decided":
		decision := c.Decision
		if c.Kind == "review.edited" {
			decision = "edit"
			if !validReplacement(c.Body) {
				return change{}, false
			}
		} else if decision != "approve" && decision != "reject" {
			return change{}, false
		}
		if t.Phase != "review" || !plan.ValidID(c.CommandID) || !policy.RecordedOperator(c.Actor, reviewOperation(decision)) {
			return change{}, false
		}
		out, err := r.reviewCommand(t, s, c.Actor, c.CommandID, decision, c.Body)
		return out, err == nil
	}
	return change{}, false
}

func (r *run) installReview(t *task, c change) {
	switch c.Kind {
	case "review.requested":
		t.review = &reviewState{Review: *c.Review, gate: *c.Gate}
	case "review.invalidated":
		t.review.Review, t.review.gate = *c.Review, *c.Gate
		if !c.Review.AllowEdit {
			t.review.replacement = nil
		}
	case "review.edited":
		t.review.Review, t.review.replacement = *c.Review, c.Body.Clone()
	case "review.decided":
		if c.Decision == "reject" {
			t.review = nil
		}
	default:
		// Keep the accepted proposal only while its unmatched intent may
		// need recovery. Never carry it into a successor or cleanup.
		if t.effect == nil {
			t.review = nil
		}
	}
	if c.Kind == "review.edited" || c.Kind == "review.decided" {
		if r.reviewCommands == nil {
			r.reviewCommands = make(map[command]struct{})
		}
		r.reviewCommands[command{c.Actor, c.CommandID}] = struct{}{}
	}
}
