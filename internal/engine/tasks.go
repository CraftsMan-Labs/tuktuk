package engine

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"time"

	"tuktuk/internal/agent"
	"tuktuk/internal/effect"
	"tuktuk/internal/kernel"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
	"tuktuk/internal/store"
	"tuktuk/internal/workspace"
)

type Checkpoint struct {
	State  string `json:"state"`
	StepID string `json:"stepId"`
	Phase  string `json:"phase"`
}
type Task struct {
	ID string `json:"id"`
	Checkpoint
	Until      string              `json:"until,omitempty"`
	ParentID   string              `json:"parentId,omitempty"`
	Review     *Review             `json:"review,omitempty"`
	Approval   *Approval           `json:"approval,omitempty"`
	Children   []string            `json:"children,omitempty"`
	Join       string              `json:"join,omitempty"`
	WinnerID   string              `json:"winnerId,omitempty"`
	Effect     *effect.Intent      `json:"effect,omitempty"`
	IntentSeq  int                 `json:"intentSeq,omitzero"`
	Model      *ModelPreview       `json:"model,omitempty"`
	Output     *string             `json:"output,omitempty"`
	OutputKind string              `json:"outputKind,omitempty"`
	ToolCalls  []agent.Observation `json:"toolCalls,omitempty"`
}

type task struct {
	kernel.Node
	Checkpoint
	approval       int
	children       []string
	join           string
	winner         string
	effect         *effect.Intent
	intentSeq      int
	recoverEffect  bool
	review         *reviewState
	attemptOrdinal int // run-wide order, fixed when the inference intent commits
	model          *modelState
	output         *string
	outputKind     string
	toolCalls      []agent.Observation
}
type Approval struct {
	StepID      string `json:"stepId"`
	ApprovalSeq int    `json:"approvalSeq"`
	Prompt      string `json:"prompt"`
}
type change struct {
	Version     int                 `json:"version"`
	TaskID      string              `json:"taskId"`
	Kind        string              `json:"kind"`
	From        Checkpoint          `json:"from"`
	To          Checkpoint          `json:"to"`
	Prompt      string              `json:"prompt,omitempty"`
	Error       string              `json:"error,omitempty"`
	Actor       string              `json:"actor,omitempty"`
	CommandID   string              `json:"commandId,omitempty"`
	ApprovalSeq int                 `json:"approvalSeq,omitzero"`
	Decision    string              `json:"decision,omitempty"`
	FindReceipt string              `json:"findReceipt,omitempty"`
	Signal      *signalData         `json:"signal,omitempty"`
	Wait        signalWait          `json:"wait,omitzero"`
	ReceiptSeq  int                 `json:"receiptSeq,omitzero"`
	ExpiredAt   *time.Time          `json:"expiredAt,omitempty"`
	Children    []string            `json:"children,omitempty"`
	Join        string              `json:"join,omitempty"`
	WinnerID    string              `json:"winnerId,omitempty"`
	Outcome     string              `json:"outcome,omitempty"`
	Effect      *effect.Intent      `json:"effect,omitempty"`
	IntentSeq   int                 `json:"intentSeq,omitzero"`
	Resolution  string              `json:"resolution,omitempty"`
	Review      *Review             `json:"review,omitempty"`
	Gate        *effect.Gate        `json:"gate,omitempty"`
	Body        jsontext.Value      `json:"body,omitzero"`
	Model       *modelAttempt       `json:"model,omitempty"`
	Turn        int                 `json:"turn,omitzero"`
	Observation *agent.Observation  `json:"observation,omitempty"`
	Output      *string             `json:"output,omitempty"`
	ModelReason modelFailure        `json:"modelFailure,omitempty"`
	Workspace   string              `json:"workspace,omitempty"`
	Proposal    *workspace.Proposal `json:"proposal,omitempty"`
	nextPrompt  string              // Derived during revision validation, never journaled.
}

func executable(step string) Checkpoint { return Checkpoint{"pending", step, "execute"} }

func (t *task) change(kind string, to Checkpoint) change {
	return change{Version: 1, TaskID: t.ID, Kind: kind, From: t.Checkpoint, To: to}
}

func (r *run) decision(t *task, actor, id, decision string) change {
	var c change
	if decision == "approve" {
		c = t.change("approval.decided", executable(r.plan.Steps[t.StepID].OnApprove))
	} else {
		c = t.finish("approval.decided", "rejected")
	}
	c.ApprovalSeq, c.Actor, c.CommandID, c.Decision = t.approval, actor, id, decision
	return c
}

func (t *task) branch(next string, err error) change {
	if err == nil {
		return t.change("branch", executable(next))
	}
	c := t.finish("failed", "failed")
	c.Error = err.Error()
	return c
}

func (r *run) execute(t *task, expiredAt *time.Time) (change, bool) {
	s := r.plan.Steps[t.StepID]
	if t.State == "sleeping" {
		return r.signalStep(t, s, expiredAt)
	}
	if t.State != "pending" {
		return change{}, false
	}
	switch s.Type {
	case "approval":
		c := t.change("approval.requested", Checkpoint{"waiting", s.ID, "approval"})
		c.Prompt = s.Prompt
		return c, true
	case "signal":
		return r.signalStep(t, s, expiredAt)
	case "parallel":
		return t.spawn(s), true
	case "model":
		c := t.change("model.requested", Checkpoint{"waiting", s.ID, "model"})
		c.Prompt = s.Prompt
		return c, true
	case "agent":
		c := t.change("agent.requested", Checkpoint{"waiting", s.ID, "model"})
		c.Prompt = s.Prompt
		if !s.Chat {
			c.Prompt = r.plan.AgentProtocol.TurnPrompt(s.Prompt, s.Tools, nil, 1, s.MaxTurns)
		}
		return c, true
	case "end":
		kind := "completed"
		if t.HasLiveChildren() {
			kind = "task.completing"
		}
		return t.finish(kind, "completed"), true
	}
	// Branch computation is claimed outside the run lock.
	return change{}, false
}

func canonical(payload []byte, expected change) bool {
	// The writer omits irrelevant fields. Reject even null or zero-valued extras.
	raw, err := json.Marshal(expected, json.Deterministic(true))
	return err == nil && bytes.Equal(raw, payload)
}

func (r *run) replay(event store.Event) error {
	var c change
	if err := json.Unmarshal(event.Payload, &c, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	t := r.byID[c.TaskID]
	if t == nil || r.legacyRejected {
		return ErrConflict
	}
	if c.Kind == "signal.received" {
		return r.replayReceipt(event, t, c)
	}
	expected, ok := r.expected(t, c)
	if !ok || !canonical(event.Payload, expected) {
		return ErrConflict
	}
	if expected.Kind == "effect.intent" {
		t.recoverEffect = true
	}
	r.install(event, expected)
	switch expected.Kind {
	case "model.intent", "agent.intent", "agent.observed", "agent.approved", "agent.find_decided", "agent.find_finished":
		t.model.recovered = true
	}
	return nil
}

func (r *run) expected(t *task, c change) (change, bool) {
	s := r.plan.Steps[t.StepID]
	if c.Kind == "task.completing" && c.ExpiredAt != nil {
		if t != r.tasks[0] || c.ExpiredAt.Location() != time.UTC || !r.deadlineDue(*c.ExpiredAt) {
			return change{}, false
		}
		return t.expiration(*c.ExpiredAt), true
	}
	if c.Kind == "task.completing" && (c.Actor != "" || c.CommandID != "") {
		return r.cancelIntent(t, c.Actor, c.CommandID)
	}
	// Unbudgeted journals can predate the service limit. Count those intents
	// without rejecting history; the current ceiling still applies on resume.
	if r.overExplicitBudget(c.Kind) {
		return change{}, false
	}
	if c.Kind == "failed" && r.attemptsExhausted(t) {
		return r.budgetFailure(t), true
	}
	switch c.Kind {
	case "effect.intent", "effect.accepted", "effect.uncertain", "effect.resolved":
		return r.expectedEffect(t, s, c)
	case "model.intent", "model.completed", "model.paused", "model.uncertain":
		return r.expectedModel(t, s, c)
	case "agent.accepted", "agent.declined", "agent.revised":
		return r.agentReview(t, c.Actor, c.reviewRequest())
	case "agent.intent", "agent.observed", "agent.completed", "agent.failed", "agent.uncertain", "agent.paused",
		"agent.proposed", "agent.approved", "agent.rejected", "agent.drafted",
		"agent.find", "agent.find_decided", "agent.find_finished":
		return r.expectedAgent(t, s, c)
	}
	if expected, ok := r.control(t); ok {
		return expected, true
	}
	if t.Blocked() || t.Terminal != 0 {
		return change{}, false
	}
	switch c.Kind {
	case "review.requested", "review.edited", "review.decided", "review.invalidated":
		return r.expectedReview(t, s, c)
	}
	switch {
	case t.approval != 0:
		if !policy.RecordedOperator(c.Actor, policy.ApprovalDecide) || !plan.ValidID(c.CommandID) || (c.Decision != "approve" && c.Decision != "reject") {
			return change{}, false
		}
		return r.decision(t, c.Actor, c.CommandID, c.Decision), true
	case t.State == "pending" && s.Type == "branch":
		next, err := s.Next(r.input)
		return t.branch(next, err), true
	case s.Type == "effect" && (t.State == "pending" || t.Phase == "review"):
		// Revocation is a historical fact, not today's config. A recorded
		// gate denial can additionally be checked against the historical gate.
		if c.Gate != nil {
			if _, err := c.Gate.Apply(t.reviewBody(s, *c.Gate)); err == nil {
				return change{}, false
			}
		}
		return t.effectDenied(c.Gate), true
	default:
		if c.ExpiredAt != nil && (c.ExpiredAt.IsZero() || c.ExpiredAt.Location() != time.UTC || !expired(s, *c.ExpiredAt)) {
			return change{}, false
		}
		return r.execute(t, c.ExpiredAt)
	}
}

func (r *run) install(event store.Event, c change) {
	t := r.byID[c.TaskID]
	if t.Phase == "join" && c.To.Phase != "join" {
		t.EndJoin()
	}
	switch c.Kind {
	case "model.intent", "agent.intent":
		r.modelAttempts++
		t.attemptOrdinal = r.modelAttempts
	case "agent.completed", "agent.accepted":
		t.outputKind = ""
		if !r.plan.Steps[t.StepID].Chat {
			t.outputKind = "agent"
		}
	case "model.completed":
		t.outputKind = ""
	}
	t.Checkpoint = c.To
	t.approval = 0
	t.installEffect(event.Seq, c)
	r.installReview(t, c)
	previousModel := t.model
	r.installModel(t, event.Seq, c)
	if c.Kind == "effect.resolved" {
		if r.resolutions == nil {
			r.resolutions = make(map[command]struct{})
		}
		r.resolutions[command{c.Actor, c.CommandID}] = struct{}{}
	}
	if c.Kind == "approval.requested" {
		t.approval = event.Seq
	}
	if c.Kind == "parallel.spawn" {
		t.children, t.join, t.winner = c.Children, c.Join, ""
		t.BeginJoin(c.Join, len(c.Children))
		for i, entry := range r.plan.Steps[t.StepID].Children {
			child := &task{Node: kernel.Node{ID: c.Children[i]}, Checkpoint: executable(entry)}
			t.Attach(&child.Node)
			r.tasks = append(r.tasks, child)
			r.byID[child.ID] = child
		}
	}
	if c.WinnerID != "" {
		t.winner = c.WinnerID
	}
	if c.To.State == "completing" || c.Kind == "task.completing" {
		stop := c.Kind == "task.completing" && (c.Actor != "" || c.WinnerID != "" || c.ExpiredAt != nil) ||
			c.Kind == "agent.rejected" || c.Kind == "agent.declined" ||
			c.Outcome == "failed" && (c.Kind == "agent.failed" || c.Kind == "agent.uncertain")
		t.Complete(c.Outcome, stop)
	}
	if c.Kind == "task.completing" && c.Actor != "" {
		if r.cancellations == nil {
			r.cancellations = make(map[command]struct{})
		}
		r.cancellations[command{c.Actor, c.CommandID}] = struct{}{}
	}
	if c.To.Phase == "done" {
		t.Settle(event.Seq, t.State)
	}
	for active, cancel := range r.activeWork {
		if active.Blocked() {
			cancel()
		}
	}
	r.modern = true
	r.updateStatus()
	if r.agents != nil {
		r.trackAgent(t, previousModel, event.Seq, c)
	}
}

func (r *run) updateStatus() {
	if root := r.tasks[0]; root.Terminal != 0 {
		r.Status = root.State
		return
	}
	for _, t := range r.tasks {
		if t.Phase == "reconcile" || ((t.approval != 0 || t.Phase == "review" || t.Phase == "model" || t.Phase == "workspace" || t.Phase == "answer" || t.Phase == "find") && !t.Blocked()) {
			r.Status = "pending"
			return
		}
	}
	r.Status = "running"
}

func (r *run) notify(err error) {
	r.fault = err
	close(r.changed)
	r.changed = make(chan struct{})
}

func (e *Engine) commit(r *run, c change) error {
	if r.fault != nil {
		return r.fault
	}
	// Never admit fresh consent late, even while a different task owns the
	// drain. Reconciliation and stop remain available after the deadline.
	if c.Actor != "" && c.Kind != "effect.resolved" && c.Kind != "task.completing" && e.deadlineDue(r) {
		e.reschedule()
		return ErrConflict
	}
	if r.overBudget(c.Kind) {
		return ErrConflict
	}
	event, err := r.history.Append(e.root, r.ID, "task.transition", c)
	if err == nil {
		r.install(event, c)
		if c.From.State == "sleeping" || c.To.State == "sleeping" || c.To.State == "completing" {
			e.reschedule()
		}
	}
	r.notify(err)
	return err
}
