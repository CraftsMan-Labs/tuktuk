package engine

import (
	"tuktuk/internal/agent"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

// AgentReview names a committed draft or workspace proposal. The operator
// supplies feedback, never a replacement for the model's original request.
type AgentReview struct {
	TaskID    string `json:"taskId"`
	Seq       int    `json:"seq"`
	CommandID string `json:"commandId"`
	Decision  string `json:"decision"`
	Feedback  string `json:"feedback,omitempty"`
}

func (c AgentReview) valid() bool {
	if !plan.ValidID(c.TaskID) || c.Seq <= 0 || !plan.ValidID(c.CommandID) {
		return false
	}
	switch c.Decision {
	case "accept", "reject":
		return c.Feedback == ""
	case "revise":
		return agent.ValidFeedback(c.Feedback)
	}
	return false
}

func (c change) reviewRequest() AgentReview {
	d := AgentReview{TaskID: c.TaskID, Seq: c.ApprovalSeq, CommandID: c.CommandID, Decision: c.Decision}
	if c.Observation != nil {
		d.Feedback = c.Observation.Feedback
	}
	return d
}

func (r *run) recordAgentReview(c change) {
	if r.agentReviews == nil {
		r.agentReviews = make(map[command]AgentReview)
	}
	r.agentReviews[command{c.Actor, c.CommandID}] = c.reviewRequest()
}

func (e *Engine) ReviewAgent(actor, id string, c AgentReview) (View, error) {
	if !operatorCommand(actor, policy.AgentReview, id) {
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
	if prior, used := r.agentReviews[command{actor, c.CommandID}]; used {
		if prior != c {
			return View{}, ErrConflict
		}
		return e.commandView(r, nil)
	}
	t := r.byID[c.TaskID]
	if t == nil {
		return View{}, ErrMissing
	}
	if !r.ownsStep(t, t.StepID) || (t.Phase == "workspace" && !operatorCommand(actor, policy.WorkspaceDecide, id)) {
		return View{}, policy.ErrDenied
	}
	d, ok := r.agentReview(t, actor, c)
	if !ok {
		return View{}, ErrConflict
	}
	if err := e.commit(r, d); err != nil {
		return View{}, err
	}
	if c.Decision != "revise" {
		e.drainLocked(r)
	}
	return e.commandView(r, r.fault)
}

// Replay derives the observation from the pending review, so a journal entry
// cannot substitute another task's answer or report a returned edit as applied.
func (r *run) agentReview(t *task, actor string, c AgentReview) (change, bool) {
	if (t.Phase != "answer" && t.Phase != "workspace") || t.Blocked() || t.model.seq != c.Seq || !c.valid() || !policy.RecordedOperator(actor, policy.AgentReview) {
		return change{}, false
	}
	if _, used := r.agentReviews[command{actor, c.CommandID}]; used {
		return change{}, false
	}
	if t.Phase == "workspace" && (c.Decision != "revise" || !policy.RecordedOperator(actor, policy.WorkspaceDecide)) {
		return change{}, false
	}
	s, a := r.plan.Steps[t.StepID], t.model.agent
	var d change
	switch c.Decision {
	case "accept":
		d = t.change("agent.accepted", executable(s.NextStep))
	case "reject":
		d = t.finish("agent.declined", "rejected")
	case "revise":
		if a.attempts >= s.MaxTurns {
			return change{}, false
		}
		o := agent.Observation{Tool: "answer", Input: a.draft, Result: "not accepted"}
		if t.Phase == "workspace" {
			o = a.pending.request
			o.Result = "not applied"
		}
		o.Feedback = c.Feedback
		d = t.change("agent.revised", Checkpoint{"waiting", s.ID, "model"})
		d.Observation = &o
		d.nextPrompt = r.plan.AgentProtocol.TurnPrompt(s.Prompt, s.Tools, append(a.history, o), a.attempts+1, s.MaxTurns)
		if len(d.nextPrompt) > agent.MaxPromptBytes {
			return change{}, false
		}
	}
	d.Turn, d.Actor, d.CommandID, d.ApprovalSeq, d.Decision = a.attempts, actor, c.CommandID, c.Seq, c.Decision
	return d, true
}
