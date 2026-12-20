package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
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
	Token     string `json:"token,omitempty"`
}

func (c FindDecision) valid() bool {
	if !validFindTarget(c.RunID, c.TaskID, c.Seq) || !plan.ValidID(c.CommandID) {
		return false
	}
	switch c.Scope {
	case "share", "private":
		return c.Token != "" && len(c.Token) <= 256
	case "home", "machine", "reject":
		return c.Token == ""
	}
	return false
}

func validFindTarget(runID, taskID string, seq int) bool {
	return plan.ValidID(runID) && plan.ValidID(taskID) && seq > 0
}

type findReceipt struct {
	taskID string
	seq    int
	scope  string
	digest string
}

func (c FindDecision) receipt() findReceipt {
	d := findReceipt{taskID: c.TaskID, seq: c.Seq, scope: c.Scope}
	if c.Token != "" {
		d.digest = fmt.Sprintf("%x", sha256.Sum256([]byte(c.Token)))
	}
	return d
}

func validFindDigest(digest string) bool {
	if len(digest) != 2*sha256.Size {
		return false
	}
	for i := range len(digest) {
		b := digest[i]
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return false
		}
	}
	return true
}

// PendingFind snapshots a committed file search proposal after verifying its
// current account binding. A caller must recheck it after any preview I/O.
func (e *Engine) PendingFind(actor, runID, taskID string, seq int) (pathsearch.Query, string, error) {
	if !operatorCommand(actor, policy.AgentReview, runID) || !findProfileAllowed() {
		return pathsearch.Query{}, "", policy.ErrDenied
	}
	if !validFindTarget(runID, taskID, seq) {
		return pathsearch.Query{}, "", ErrInvalid
	}
	if !e.beginWork() {
		return pathsearch.Query{}, "", ErrStopping
	}
	defer e.endWork()
	r := e.lookup(runID)
	if r == nil {
		return pathsearch.Query{}, "", ErrMissing
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fault != nil {
		return pathsearch.Query{}, "", r.fault
	}
	t := r.byID[taskID]
	if t == nil {
		return pathsearch.Query{}, "", ErrMissing
	}
	if !r.pendingFind(t, actor, seq) || e.deadlineDue(r) {
		return pathsearch.Query{}, "", ErrConflict
	}
	q, ok := t.shareableFind()
	if !ok {
		return pathsearch.Query{}, "", ErrConflict
	}
	s, binding := r.plan.Steps[t.StepID], t.model.lockedBinding
	r.mu.Unlock()
	mode, err := e.findSharing(e.life.ctx, s, binding)
	r.mu.Lock()
	switch {
	case e.life.ctx.Err() != nil:
		return pathsearch.Query{}, "", ErrStopping
	case r.fault != nil:
		return pathsearch.Query{}, "", r.fault
	case !r.pendingFind(t, actor, seq) || e.deadlineDue(r):
		return pathsearch.Query{}, "", ErrConflict
	case !operatorCommand(actor, policy.AgentReview, runID) || !findProfileAllowed():
		return pathsearch.Query{}, "", policy.ErrDenied
	case err != nil:
		return pathsearch.Query{}, "", err
	}
	return q, mode, nil
}

// The original decision call owns the ephemeral text. The scheduler may use
// the callback only while executing the newly accepted decision, not on replay.
type findScan struct {
	run  func(context.Context, pathsearch.Query) (string, error)
	text string
}

func (e *Engine) DecideFind(actor string, c FindDecision, scan func(context.Context, pathsearch.Query) (string, error)) (View, string, error) {
	return e.decideFind(actor, c, scan, nil, nil, false)
}

// DecideFindDisclosure resolves an opaque server-issued token only for fresh
// authority. The resolver supplies the approved snapshot for share, or no
// data for private. The validity check must not perform I/O; it confirms the
// reserved token is still current immediately before the journal commit.
func (e *Engine) DecideFindDisclosure(actor string, c FindDecision, resolve func(context.Context, string) (string, error), stillValid func() bool) (View, string, error) {
	return e.decideFind(actor, c, nil, resolve, stillValid, true)
}

func (e *Engine) decideFind(actor string, c FindDecision, scan func(context.Context, pathsearch.Query) (string, error), resolve func(context.Context, string) (string, error), stillValid func() bool, disclosure bool) (View, string, error) {
	if !operatorCommand(actor, policy.AgentReview, c.RunID) {
		return View{}, "", policy.ErrDenied
	}
	if !c.valid() || disclosure != (c.Token != "") {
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
	receipt := c.receipt()
	if prior, used := r.findCommands[command{actor, c.CommandID}]; used {
		if prior != receipt {
			return View{}, "", ErrConflict
		}
		v, err := e.commandView(r, nil)
		return v, "", err
	}
	t := r.byID[c.TaskID]
	if t == nil {
		return View{}, "", ErrMissing
	}
	if !r.pendingFind(t, actor, c.Seq) || r.activeWork[t] != nil {
		return View{}, "", ErrConflict
	}
	var result string
	switch {
	case disclosure:
		if _, ok := t.shareableFind(); !ok || r.findTokenUsed(receipt.digest) {
			return View{}, "", ErrConflict
		}
		if resolve == nil || stillValid == nil {
			return View{}, "", ErrInvalid
		}
		var err error
		result, err = e.resolveFindLocked(r, t, resolve)
		if err != nil {
			return View{}, "", err
		}
		if c.Scope == "private" && result != "" {
			return View{}, "", ErrInvalid
		}
	case c.Scope != "reject":
		if !findProfileAllowed() {
			return View{}, "", policy.ErrDenied
		}
		if scan == nil {
			return View{}, "", ErrInvalid
		}
	}
	d, ok := r.findDecision(t, actor, c.CommandID, receipt, result)
	if !ok || disclosure && !stillValid() {
		return View{}, "", ErrConflict
	}
	if err := e.commit(r, d); err != nil {
		return View{}, "", err
	}
	work := findScan{run: scan}
	if d.To.Phase == "find_apply" {
		t.model.agent.findScan = &work
	}
	e.drainLocked(r)
	v, err := e.commandView(r, r.fault)
	if err != nil || t.State == "cancelled" || t.Blocked() || e.life.ctx.Err() != nil || !findProfileAllowed() {
		return v, "", err
	}
	return v, work.text, nil
}

func (e *Engine) resolveFindLocked(r *run, t *task, resolve func(context.Context, string) (string, error)) (string, error) {
	if !findProfileAllowed() {
		return "", policy.ErrDenied
	}
	ctx, ok := e.taskWorkLocked(r, t)
	if !ok {
		if e.life.ctx.Err() != nil {
			return "", ErrStopping
		}
		return "", ErrConflict
	}
	defer e.finishTaskWorkLocked(r, t)
	s, binding, actor := r.plan.Steps[t.StepID], t.model.lockedBinding, t.model.actor
	r.mu.Unlock()
	result, err := e.resolveFind(ctx, s, binding, resolve)
	r.mu.Lock()
	switch {
	case e.life.ctx.Err() != nil:
		return "", ErrStopping
	case r.fault != nil:
		return "", r.fault
	case ctx.Err() != nil || t.Blocked() || e.deadlineDue(r):
		return "", ErrConflict
	case !operatorCommand(actor, policy.AgentReview, r.ID) || !findProfileAllowed():
		return "", policy.ErrDenied
	}
	return result, err
}

func (e *Engine) resolveFind(ctx context.Context, s plan.Step, binding string, resolve func(context.Context, string) (string, error)) (string, error) {
	mode, err := e.findSharing(ctx, s, binding)
	if err != nil {
		return "", err
	}
	if mode != "ask" && mode != "selected" {
		return "", policy.ErrDenied
	}
	result, err := resolve(ctx, mode)
	if err != nil {
		return "", err
	}
	current, err := e.findSharing(ctx, s, binding)
	if err != nil {
		return "", err
	}
	if mode != current {
		return "", policy.ErrDenied
	}
	return result, nil
}

func (e *Engine) findSharing(ctx context.Context, s plan.Step, binding string) (string, error) {
	mode, err := model.FindSharing(ctx, e.root, s.Account, s.Model, binding)
	switch {
	case errors.Is(err, model.ErrBinding), errors.Is(err, model.ErrNotFound), errors.Is(err, model.ErrNotAllowed),
		errors.Is(err, model.ErrDisabled), errors.Is(err, model.ErrAuth), errors.Is(err, model.ErrInspectionRequired):
		return "", policy.ErrDenied
	}
	return mode, err
}

func (r *run) pendingFind(t *task, actor string, seq int) bool {
	return t.Phase == "find" && !t.Blocked() && r.ownsStep(t, t.StepID) &&
		t.model.seq == seq && actor == t.model.actor && policy.RecordedOperator(actor, policy.AgentReview)
}

func (t *task) shareableFind() (pathsearch.Query, bool) {
	q, ok := pathsearch.ParseQuery(t.model.agent.find.Input)
	return q, ok && q.Kind != "folder"
}

func (c change) findReceipt() findReceipt {
	return findReceipt{taskID: c.TaskID, seq: c.ApprovalSeq, scope: c.Decision, digest: c.FindReceipt}
}

func (r *run) recordFindCommand(c change) {
	if r.findCommands == nil {
		r.findCommands = make(map[command]findReceipt)
	}
	r.findCommands[command{c.Actor, c.CommandID}] = c.findReceipt()
}

func (r *run) findTokenUsed(digest string) bool {
	for _, receipt := range r.findCommands {
		if receipt.digest == digest {
			return true
		}
	}
	return false
}

func (r *run) findDecision(t *task, actor, commandID string, receipt findReceipt, result string) (change, bool) {
	if !r.pendingFind(t, actor, receipt.seq) || receipt.taskID != t.ID || !plan.ValidID(commandID) {
		return change{}, false
	}
	if _, used := r.findCommands[command{actor, commandID}]; used {
		return change{}, false
	}
	d := t.agentResult("agent.find_decided", Checkpoint{"waiting", t.StepID, "find_apply"})
	d.Actor, d.CommandID, d.ApprovalSeq, d.Decision, d.FindReceipt = actor, commandID, receipt.seq, receipt.scope, receipt.digest
	var status string
	switch receipt.scope {
	case "share", "private":
		if _, ok := t.shareableFind(); !ok || !validFindDigest(receipt.digest) || r.findTokenUsed(receipt.digest) {
			return change{}, false
		}
		if receipt.scope == "share" {
			if !pathsearch.ValidShared(result) {
				return change{}, false
			}
			status = result
		} else {
			status = agent.FindPrivate
		}
	case "home", "machine", "reject":
		if receipt.digest != "" {
			return change{}, false
		}
		if receipt.scope == "reject" {
			status = agent.FindDeclined
		}
	default:
		return change{}, false
	}
	if status != "" {
		o := *t.model.agent.find
		o.Result = status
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
