package engine

import (
	"encoding/json/jsontext"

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

func (e *Engine) Start(actor string, c Start) (View, error) {
	if !policy.Check(actor, "run:start", c.PlanID).Allowed {
		return View{}, policy.ErrDenied
	}
	return e.start(actor, c.PlanID, c.CommandID, c.Input)
}

func (e *Engine) Decide(actor, id string, c Decision) (View, error) {
	if !policy.Check(actor, "approval:decide", id).Allowed {
		return View{}, policy.ErrDenied
	}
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
			if t.approval == c.ApprovalSeq && t.StepID == c.StepID && !r.blocked(t) {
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
	if !policy.Check(actor, "task:cancel", id).Allowed {
		return View{}, policy.ErrDenied
	}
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
