package engine

import (
	"context"
	"errors"
	"slices"
	"strings"

	"tuktuk/internal/agent"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
	"tuktuk/internal/workspace"
)

const (
	workspaceDenied      modelFailure = "workspace_denied"
	workspaceStale       modelFailure = "workspace_stale"
	workspaceUnconfirmed modelFailure = "workspace_unconfirmed"
)

// Only the server can construct an action. A decision identifies it by the
// sequence of the proposal, never by resubmitting model-controlled fields.
type workspaceAction struct {
	request  agent.Observation
	proposal workspace.Proposal
}

type WorkspaceDecision struct {
	TaskID    string `json:"taskId"`
	Seq       int    `json:"seq"`
	CommandID string `json:"commandId"`
	Decision  string `json:"decision"`
}

func validWorkspaceConsent(t *task, s plan.Step, id string) bool {
	if !slices.ContainsFunc(s.Tools, workspace.IsTool) {
		return id == ""
	}
	return plan.ValidID(id) && (t.model.agent.workspace == "" || t.model.agent.workspace == id)
}

func (c WorkspaceDecision) valid() bool {
	return plan.ValidID(c.TaskID) && c.Seq > 0 && plan.ValidID(c.CommandID) && (c.Decision == "approve" || c.Decision == "reject")
}

func (c change) workspaceDecision() WorkspaceDecision {
	return WorkspaceDecision{TaskID: c.TaskID, Seq: c.ApprovalSeq, CommandID: c.CommandID, Decision: c.Decision}
}

func (r *run) recordWorkspaceCommand(c change) {
	if r.workspaceCmds == nil {
		r.workspaceCmds = make(map[command]WorkspaceDecision)
	}
	r.workspaceCmds[command{c.Actor, c.CommandID}] = c.workspaceDecision()
}

func (e *Engine) DecideWorkspace(actor, id string, c WorkspaceDecision) (View, error) {
	if !policy.Check(actor, "workspace:decide", id).Allowed {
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
	defer r.mu.Unlock()
	if prior, used := r.workspaceCmds[command{actor, c.CommandID}]; used {
		if prior != c {
			return View{}, ErrConflict
		}
	} else {
		t := r.byID[c.TaskID]
		if t == nil {
			return View{}, ErrMissing
		}
		d, ok := r.workspaceDecision(t, actor, c)
		if !ok {
			return View{}, ErrConflict
		}
		if err := e.commit(r, d); err != nil {
			return View{}, err
		}
	}
	e.drainLocked(r)
	return r.view(0), r.fault
}

func (r *run) workspaceDecision(t *task, actor string, c WorkspaceDecision) (change, bool) {
	if t.Phase != "workspace" || r.blocked(t) || t.model.seq != c.Seq || !c.valid() || !policy.Check(actor, "workspace:decide", r.ID).Allowed {
		return change{}, false
	}
	if _, used := r.workspaceCmds[command{actor, c.CommandID}]; used {
		return change{}, false
	}
	var d change
	if c.Decision == "approve" {
		d = t.change("agent.approved", Checkpoint{"waiting", t.StepID, "apply"})
	} else {
		d = t.finish("agent.rejected", "rejected")
	}
	d.Turn = t.model.agent.attempts
	d.Actor, d.CommandID, d.ApprovalSeq, d.Decision = actor, c.CommandID, c.Seq, c.Decision
	return d, true
}

func workspaceRead(tool string) bool {
	return tool == "read_file" || tool == "search" || tool == "go_diagnostics"
}

// Workspace bytes are historical data, unlike a recomputable pure result.
// Validate their shape and authority without opening any file during replay.
func (t *task) expectedRead(s plan.Step, o *agent.Observation) (change, bool) {
	if o.Feedback != "" || !slices.Contains(s.Tools, o.Tool) || !workspace.ValidInput(o.Tool, o.Input) || len(o.Result) > workspace.MaxResultBytes || strings.IndexByte(o.Result, 0) >= 0 {
		return change{}, false
	}
	c := t.agentResult("agent.observed", Checkpoint{"waiting", s.ID, "agent"})
	c.Observation = o
	return c, true
}

func (t *task) expectedProposal(s plan.Step, c change) (change, bool) {
	o := c.Observation
	if o == nil || o.Result != "" || o.Feedback != "" || c.Proposal == nil || !slices.Contains(s.Tools, o.Tool) || !workspace.ValidProposal(o.Tool, o.Input, *c.Proposal) {
		return change{}, false
	}
	d := t.agentResult("agent.proposed", Checkpoint{"waiting", s.ID, "workspace"})
	d.Observation, d.Proposal, d.Workspace = o, c.Proposal, t.model.agent.workspace
	return d, true
}

func (r *run) expectedWorkspace(t *task, s plan.Step, c change) (change, bool) {
	if t.Phase == "workspace" {
		return r.workspaceDecision(t, c.Actor, c.workspaceDecision())
	}
	if c.Kind == "agent.failed" && (c.ModelReason == workspaceUnconfirmed || c.ModelReason == workspaceDenied || c.ModelReason == workspaceStale) {
		return r.workspaceFailure(t, s, c.ModelReason), true
	}
	if c.Kind != "agent.observed" || c.Observation == nil {
		return change{}, false
	}
	return t.actionResult(c.Observation.Result)
}

func (t *task) actionResult(result string) (change, bool) {
	o := t.model.agent.pending.request
	switch o.Tool {
	case "edit_file":
		if result != "edit applied" {
			return change{}, false
		}
	case "run_check":
		if result != "check passed" && result != "check failed" {
			return change{}, false
		}
	default:
		return change{}, false
	}
	o.Result = result
	c := t.agentResult("agent.observed", Checkpoint{"waiting", t.StepID, "agent"})
	c.Observation = &o
	return c, true
}

func (r *run) workspaceFailure(t *task, s plan.Step, reason modelFailure) change {
	blocked := r.blocked(t)
	c := t.agentFailure(s, "agent.failed", reason, blocked)
	if blocked {
		// Keep the stop outcome. Control can now finish cancellation without
		// losing the record that the approved action may have taken place.
		c.To, c.Outcome = Checkpoint{"waiting", s.ID, "agent"}, ""
	}
	return c
}

// As with inference, the drain owns this task while I/O is in flight. A stop
// cancels discovery or the checker but cannot undo an already committed edit.
func (e *Engine) workspaceIOLocked(r *run, t *task, s plan.Step, o agent.Observation) (string, *workspace.Proposal, modelFailure) {
	m := t.model
	a := m.agent
	if !r.agentCanInfer(t, s) || r.blocked(t) {
		return "", nil, workspaceDenied
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.activeModel, m.cancel = t, cancel
	r.mu.Unlock()
	defer func() {
		cancel()
		r.mu.Lock()
		r.activeModel, m.cancel = nil, nil
	}()
	g, err := model.Workspace(ctx, e.root, s.Account, s.Model, m.lockedBinding, s.Tools)
	if err != nil || g.ID != a.workspace || ctx.Err() != nil {
		return "", nil, workspaceDenied
	}
	if a.pending != nil {
		result, err := workspace.Apply(ctx, e.root, g, o.Tool, o.Input, a.pending.proposal)
		if errors.Is(err, workspace.ErrStale) {
			return "", nil, workspaceStale
		}
		if err != nil {
			return "", nil, workspaceUnconfirmed
		}
		return result, nil, ""
	}
	result, p, err := workspace.Prepare(e.root, g, o.Tool, o.Input)
	if err != nil {
		return "", nil, workspaceDenied
	}
	return result, p, ""
}

func (e *Engine) prepareWorkspaceLocked(r *run, t *task, s plan.Step, o agent.Observation) {
	result, p, reason := e.workspaceIOLocked(r, t, s, o)
	if r.blocked(t) {
		e.commit(r, t.agentFailure(s, "agent.paused", modelStopped, true))
		return
	}
	var c change
	var ok bool
	if reason == "" {
		o.Result = result
		if workspaceRead(o.Tool) {
			c, ok = t.expectedRead(s, &o)
		} else {
			c, ok = t.expectedProposal(s, change{Observation: &o, Proposal: p})
		}
	}
	if !ok {
		c = r.workspaceFailure(t, s, workspaceDenied)
	}
	e.commit(r, c)
}

func (e *Engine) applyWorkspaceLocked(r *run, t *task, s plan.Step) {
	if t.model.recovered {
		e.commit(r, r.workspaceFailure(t, s, workspaceUnconfirmed))
		return
	}
	result, _, reason := e.workspaceIOLocked(r, t, s, t.model.agent.pending.request)
	if reason != "" {
		e.commit(r, r.workspaceFailure(t, s, reason))
		return
	}
	c, ok := t.actionResult(result)
	if !ok {
		c = r.workspaceFailure(t, s, workspaceUnconfirmed)
	}
	e.commit(r, c)
}
