package engine

import (
	"context"
	"slices"

	"tuktuk/internal/agent"
	"tuktuk/internal/deployment"
	"tuktuk/internal/model"
	"tuktuk/internal/pathsearch"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

const privateFindTool = "find_path"

func hasPrivateFind(tools []string) bool { return slices.Contains(tools, privateFindTool) }

func findProfileAllowed() bool {
	p, err := deployment.Current()
	return err == nil && (p == deployment.Legacy || p == deployment.Connected)
}

// FindDecision identifies the committed proposal, never a client-supplied query.
type FindDecision struct {
	RunID     string `json:"runId"`
	TaskID    string `json:"taskId"`
	Seq       int    `json:"seq"`
	CommandID string `json:"commandId"`
	Scope     string `json:"scope"`
}

func (c FindDecision) valid() bool {
	return plan.ValidID(c.RunID) && plan.ValidID(c.TaskID) && plan.ValidID(c.CommandID) && c.Seq > 0 &&
		(c.Scope == "home" || c.Scope == "machine" || c.Scope == "reject")
}

// The original decision call owns the ephemeral text. The scheduler may use
// the callback only while executing the newly accepted decision, not on replay.
type findScan struct {
	run  func(context.Context, pathsearch.Query) (string, error)
	text string
}

func (e *Engine) DecideFind(actor string, c FindDecision, scan func(context.Context, pathsearch.Query) (string, error)) (View, string, error) {
	if !operatorCommand(actor, policy.AgentReview, c.RunID) {
		return View{}, "", policy.ErrDenied
	}
	if !c.valid() {
		return View{}, "", ErrInvalid
	}
	if !e.beginWork() {
		return View{}, "", ErrStopping
	}
	defer e.endWork()
	r := e.lookup(c.RunID)
	if r == nil {
		return View{}, "", ErrMissing
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fault != nil {
		return View{}, "", r.fault
	}
	if prior, used := r.findCommands[command{actor, c.CommandID}]; used {
		if prior != c {
			return View{}, "", ErrConflict
		}
		v, err := e.commandView(r, nil)
		return v, "", err
	}
	t := r.byID[c.TaskID]
	if t == nil {
		return View{}, "", ErrMissing
	}
	d, ok := r.findDecision(t, actor, c)
	if !ok {
		return View{}, "", ErrConflict
	}
	if c.Scope != "reject" {
		if !findProfileAllowed() {
			return View{}, "", policy.ErrDenied
		}
		if scan == nil {
			return View{}, "", ErrInvalid
		}
	}
	if err := e.commit(r, d); err != nil {
		return View{}, "", err
	}
	work := findScan{run: scan}
	if c.Scope != "reject" {
		t.model.agent.findScan = &work
	}
	e.drainLocked(r)
	v, err := e.commandView(r, r.fault)
	if err != nil || t.State == "cancelled" || t.Blocked() || e.life.ctx.Err() != nil || !findProfileAllowed() {
		return v, "", err
	}
	return v, work.text, nil
}

func (r *run) readFindDecision(c change) FindDecision {
	return FindDecision{RunID: r.ID, TaskID: c.TaskID, Seq: c.ApprovalSeq, CommandID: c.CommandID, Scope: c.Decision}
}

func (r *run) recordFindCommand(c change) {
	if r.findCommands == nil {
		r.findCommands = make(map[command]FindDecision)
	}
	r.findCommands[command{c.Actor, c.CommandID}] = r.readFindDecision(c)
}

func (r *run) findDecision(t *task, actor string, c FindDecision) (change, bool) {
	if t.Phase != "find" || t.Blocked() || t.model.seq != c.Seq || c.RunID != r.ID || c.TaskID != t.ID ||
		!r.ownsStep(t, t.StepID) || !c.valid() || actor != t.model.actor || !policy.RecordedOperator(actor, policy.AgentReview) {
		return change{}, false
	}
	if _, used := r.findCommands[command{actor, c.CommandID}]; used {
		return change{}, false
	}
	d := t.agentResult("agent.find_decided", Checkpoint{"waiting", t.StepID, "find_apply"})
	d.Actor, d.CommandID, d.ApprovalSeq, d.Decision = actor, c.CommandID, c.Seq, c.Scope
	if c.Scope == "reject" {
		o := *t.model.agent.find
		o.Result = agent.FindDeclined
		d.Observation = &o
		d.To.Phase = "agent"
	}
	return d, true
}

func (t *task) expectedFind(s plan.Step, o *agent.Observation) (change, bool) {
	if o == nil || o.Tool != privateFindTool || o.Result != "" || !t.validNativeCall(s, *o) {
		return change{}, false
	}
	return t.agentFind(o), true
}

func (t *task) agentFind(o *agent.Observation) change {
	c := t.agentResult("agent.find", Checkpoint{"waiting", t.StepID, "find"})
	c.Observation = o
	return c
}

func (t *task) findFinished(resolution string) (change, bool) {
	c := t.agentResult("agent.find_finished", Checkpoint{"waiting", t.StepID, "agent"})
	c.Resolution = resolution
	o := *t.model.agent.find
	switch {
	case resolution == "incomplete":
		o.Result = agent.FindIncomplete
	case resolution == "private" && !t.Blocked():
		o.Result = agent.FindPrivate
	case resolution == "interrupted" && !t.Blocked():
		o.Result = agent.FindIncomplete
		c.To.Phase = "model"
		c.Error = "The private search did not complete with current authority. Confirm again to continue without search results."
	default:
		return change{}, false
	}
	c.Observation = &o
	return c, true
}

func (e *Engine) applyFindLocked(r *run, t *task, s plan.Step) {
	m := t.model
	work := m.agent.findScan
	var text string
	resolution := "interrupted"
	if !m.recovered && work != nil {
		text, resolution = e.scanFindLocked(r, t, s, work)
	}
	if e.life.ctx.Err() != nil {
		return
	}
	if t.Blocked() {
		text, resolution = "", "incomplete"
	}
	c, _ := t.findFinished(resolution)
	if e.commit(r, c) == nil && work != nil {
		work.text = text
	}
}

func (e *Engine) scanFindLocked(r *run, t *task, s plan.Step, work *findScan) (string, string) {
	defer e.expireLocked(r)
	ctx, ok := e.taskWorkLocked(r, t)
	if !ok {
		return "", "interrupted"
	}
	defer e.finishTaskWorkLocked(r, t)
	m := t.model
	if m.intentSeq <= m.seq || !r.ownsStep(t, t.StepID) || !operatorCommand(m.actor, policy.AgentReview, r.ID) {
		return "", "interrupted"
	}
	query, ok := pathsearch.ParseQuery(m.agent.find.Input)
	if !ok {
		return "", "interrupted"
	}
	r.mu.Unlock()
	defer r.mu.Lock()
	bound := func() bool {
		return ctx.Err() == nil && findProfileAllowed() && model.CheckBinding(ctx, e.root, s.Account, s.Model, m.lockedBinding) == nil &&
			ctx.Err() == nil && findProfileAllowed()
	}
	if !bound() {
		return "", "interrupted"
	}
	text, err := work.run(ctx, query)
	if !bound() {
		return "", "interrupted"
	}
	if err != nil || text == "" {
		return text, "incomplete"
	}
	return text, "private"
}
