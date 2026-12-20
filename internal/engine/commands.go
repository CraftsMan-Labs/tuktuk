package engine

import (
	"encoding/json/jsontext"

	"tuktuk/internal/deployment"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

type Start struct {
	PlanID    string         `json:"planId"`
	Input     jsontext.Value `json:"input"`
	CommandID string         `json:"commandId"`
}

type Decision struct {
	RunID       string `json:"runId"`
	StepID      string `json:"stepId"`
	ApprovalSeq int    `json:"approvalSeq"`
	Decision    string `json:"decision"`
	CommandID   string `json:"commandId"`
}

type CancelRequest struct {
	TaskID    string `json:"taskId"`
	CommandID string `json:"commandId"`
}

func liveAuthorization(actor policy.Actor, op policy.Operation, resource policy.Resource) policy.Decision {
	profile, err := deployment.Current()
	if err != nil {
		return policy.Decision{}
	}
	return policy.Authorize(profile, policy.Request{Actor: actor, Operation: op, Resource: resource})
}

func operatorCommand(actor string, op policy.Operation, runID string) bool {
	return liveAuthorization(policy.AuthenticatedOperator(actor), op, policy.CommandTarget{Run: runID}).Permits(0)
}

func (r *run) ownsStep(t *task, step string) bool {
	owner, ok := r.plan.Owners[step]
	return ok && r.byID[t.ID] == t && (owner == "" && t.ID == r.ID || owner != "" && t.ID == childID(owner))
}

func (r *run) taskScope(t *task) policy.TaskScope {
	ref := policy.TaskRef{Run: r.ID, Task: t.ID, Step: t.StepID}
	if !r.ownsStep(t, t.StepID) {
		return policy.TaskScope{}
	}
	s := r.plan.Steps[t.StepID]
	scope := policy.TaskScope{TaskRef: ref, Action: s.Action, Account: s.Account, Model: s.Model, Tools: s.Tools}
	if m := t.model; m != nil {
		scope.Binding = m.lockedBinding
		if scope.Binding == "" {
			scope.Binding = m.attemptBinding
		}
		if m.agent != nil {
			scope.Workspace = m.agent.workspace
		}
	}
	return scope
}

func (e *Engine) Start(actor string, c Start) (View, error) {
	if !liveAuthorization(policy.AuthenticatedOperator(actor), policy.RunStart, policy.StartTarget{Plan: c.PlanID}).Permits(0) {
		return View{}, policy.ErrDenied
	}
	if !e.beginWork() {
		return View{}, ErrStopping
	}
	defer e.endWork()
	return e.start(actor, c.PlanID, c.CommandID, c.Input)
}

func (e *Engine) Decide(actor, id string, c Decision) (View, error) {
	if !operatorCommand(actor, policy.ApprovalDecide, id) {
		return View{}, policy.ErrDenied
	}
	if !e.beginWork() {
		return View{}, ErrStopping
	}
	defer e.endWork()
	if !plan.ValidID(c.CommandID) || (c.Decision != "approve" && c.Decision != "reject") {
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
	// Approval sequences are unique within the committed run, including across
	// siblings. The client supplies neither the successor nor the prompt.
	var target *task
	if id == c.RunID && c.ApprovalSeq > 0 {
		for _, t := range r.tasks {
			if t.approval == c.ApprovalSeq && t.StepID == c.StepID && !t.Blocked() && r.ownsStep(t, c.StepID) {
				target = t
				break
			}
		}
	}
	if target == nil {
		r.mu.Unlock()
		return View{}, ErrConflict
	}
	err := e.commit(r, r.decision(target, actor, c.CommandID, c.Decision))
	r.mu.Unlock()
	if err != nil {
		return View{}, err
	}
	return e.advance(r)
}

func (e *Engine) Cancel(actor, id string, c CancelRequest) (View, error) {
	if !operatorCommand(actor, policy.TaskCancel, id) {
		return View{}, policy.ErrDenied
	}
	if !e.beginWork() {
		return View{}, ErrStopping
	}
	defer e.endWork()
	if !plan.ValidID(c.TaskID) || !plan.ValidID(c.CommandID) {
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
	if !r.ownsStep(t, t.StepID) {
		r.mu.Unlock()
		return View{}, policy.ErrDenied
	}
	intent, ok := r.cancelIntent(t, actor, c.CommandID)
	if !ok {
		r.mu.Unlock()
		return View{}, ErrConflict
	}
	err := e.commit(r, intent)
	r.mu.Unlock()
	if err != nil {
		return View{}, err
	}
	return e.advance(r)
}
