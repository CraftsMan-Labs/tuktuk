// Package engine owns every state transition. The journal is the only durable state.
package engine

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"tuktuk/internal/agent"
	"tuktuk/internal/connector"
	"tuktuk/internal/deployment"
	"tuktuk/internal/effect"
	"tuktuk/internal/home"
	"tuktuk/internal/kernel"
	"tuktuk/internal/plan"
	"tuktuk/internal/store"
)

var (
	ErrConflict = errors.New("command or approval conflicts with committed state")
	ErrInvalid  = errors.New("invalid request")
	ErrMissing  = errors.New("run not found")
)

type command struct{ actor, id string }

type Engine struct {
	*engineState
	omitHistory bool
}

// WithoutCommandHistory returns a handle to the same running engine. Only
// command replies change; snapshots and event cursors retain their semantics.
func (e *Engine) WithoutCommandHistory() *Engine {
	return &Engine{engineState: e.engineState, omitHistory: true}
}

type engineState struct {
	life         lifecycle
	root         *os.Root
	mu           sync.RWMutex
	runs         map[string]*run
	starts       map[command]*run
	failedStarts map[command]error
	now          func() time.Time
	wake         chan struct{}
	quota        *store.Quota
	agents       *agentMonitor
}

type creation struct {
	Plan          jsontext.Value `json:"plan"`
	Input         jsontext.Value `json:"input"`
	Actor         string         `json:"actor"`
	CommandID     string         `json:"commandId"`
	Digest        string         `json:"digest"`
	Created       time.Time      `json:"created"`
	Connector     jsontext.Value `json:"connector,omitzero"`
	AgentProtocol agent.Protocol `json:"agentProtocol,omitzero"`
}

type transition struct {
	StepID      string `json:"stepId"`
	Next        string `json:"next,omitempty"`
	Prompt      string `json:"prompt,omitempty"`
	Error       string `json:"error,omitempty"`
	Decision    string `json:"decision,omitempty"`
	ApprovalSeq int    `json:"approvalSeq,omitzero"`
	Actor       string `json:"actor,omitempty"`
	CommandID   string `json:"commandId,omitempty"`
}

type Summary struct {
	ID        string           `json:"id"`
	PlanID    string           `json:"planId"`
	Status    string           `json:"status"`
	Created   time.Time        `json:"created"`
	Connector *connector.Route `json:"connector,omitempty"`
}

type View struct {
	Summary
	Task                   Task          `json:"task"`
	Tasks                  []Task        `json:"tasks"`
	Approval               *Approval     `json:"approval,omitempty"`
	Events                 []store.Event `json:"events"`
	LastSeq                int           `json:"lastSeq"`
	ModelAttemptsRemaining *int          `json:"modelAttemptsRemaining,omitempty"`
	OutputTokensRemaining  *int          `json:"outputTokensRemaining,omitempty"`
	ExecutionDeadline      time.Time     `json:"executionDeadline,omitzero"`
}

type run struct {
	mu sync.Mutex
	Summary
	plan              *plan.Plan
	input             plan.Input
	digest            string
	tasks             []*task
	byID              map[string]*task
	legacyRejected    bool
	history           *store.Journal
	projectedReceipts []receiptProjection
	changed           chan struct{}
	draining          chan struct{}
	fault             error
	modern            bool
	receipts          map[string]receipt
	cancellations     map[command]struct{}
	resolutions       map[command]struct{}
	reviewCommands    map[command]struct{}
	modelCommands     map[command]ModelRequest
	workspaceCmds     map[command]WorkspaceDecision
	agentReviews      map[command]AgentReview
	findCommands      map[command]FindDecision
	activeWork        map[*task]context.CancelFunc
	modelAttempts     int
	startCommandID    string
	agents            *agentMonitor
}

func Open(root *os.Root) (*Engine, error) {
	return open(root, time.Now)
}

func open(root *os.Root, now func() time.Time) (*Engine, error) {
	return openContext(context.Background(), root, now)
}

// OpenContext binds recovery and subsequent execution to the service, not to
// any individual client connection.
func OpenContext(ctx context.Context, root *os.Root) (*Engine, error) {
	return openContext(ctx, root, time.Now)
}

func openContext(ctx context.Context, root *os.Root, now func() time.Time) (opened *Engine, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := deployment.Current(); err != nil {
		return nil, err
	}
	if err := home.Dir(root, "workflows"); err != nil {
		return nil, err
	}
	e := replayEngine(root)
	e.agents = new(agentMonitor)
	e.quota, err = store.OpenQuota(root)
	if err != nil {
		return nil, err
	}
	e.life = newLifecycle(ctx)
	e.now = now
	e.wake = make(chan struct{}, 1)
	defer func() {
		if opened == nil {
			e.Stop()
		}
	}()
	err = store.Recover(root, func(id string, history *store.Journal, event store.Event) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := e.quota.Admit(int64(len(event.Payload))); err != nil {
			return err
		}
		return e.replayEvent(id, history, event)
	})
	if err != nil {
		return nil, err
	}
	for _, r := range e.runs {
		if r.history.Compacted() && !archiveTerminal(r) {
			return nil, errors.New("nonterminal run in compacted journal")
		}
		if err := e.quota.Reserve(r.history.DiskBytes()); err != nil {
			return nil, err
		}
		r.history.SetQuota(e.quota)
	}
	registry, gates, err := effect.LoadGrants(root)
	if err != nil {
		return nil, err
	}
	for _, r := range e.runs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if e.deadlineDue(r) {
			continue
		}
		if err := e.refreshReviews(r, registry, gates); err != nil {
			return nil, err
		}
	}
	for _, r := range e.runs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := e.settle(r); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return e, nil
}

// Offline maintenance shares validation with startup but cannot schedule work.
func replayEngine(root *os.Root) *Engine {
	return &Engine{engineState: &engineState{
		root: root, runs: make(map[string]*run), starts: make(map[command]*run),
	}}
}

func (e *Engine) replayEvent(id string, history *store.Journal, event store.Event) error {
	if event.Seq == 1 {
		if event.Type != "run.created" {
			return errors.New("missing creation event")
		}
		// Journals written before protocol pinning always used version 1.
		c := creation{AgentProtocol: agent.LegacyProtocol}
		if err := json.Unmarshal(event.Payload, &c, json.RejectUnknownMembers(true)); err != nil {
			return err
		}
		r, err := restore(id, c)
		if err != nil {
			return err
		}
		key := command{c.Actor, c.CommandID}
		if e.starts[key] != nil {
			return errors.New("duplicate start command")
		}
		r.history = history
		r.agents = e.agents
		e.runs[id], e.starts[key] = r, r
		return nil
	}
	r := e.runs[id]
	if event.Type == "task.transition" {
		if err := r.replay(event); err != nil {
			return fmt.Errorf("event %d: %w", event.Seq, err)
		}
		return nil
	}
	if r.modern {
		return errors.New("legacy event after task transition")
	}
	if r.Connector != nil {
		return errors.New("legacy event on connector run")
	}
	var t transition
	if err := json.Unmarshal(event.Payload, &t, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	if err := r.apply(event, t); err != nil {
		return fmt.Errorf("event %d: %w", event.Seq, err)
	}
	return nil
}

func digest(scope string, input jsontext.Value) (string, error) {
	data := input.Clone()
	// Normalize whitespace and object order without rounding numbers to float64.
	if err := data.Format(jsontext.ReorderRawObjects(true)); err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write([]byte(scope + "\x00"))
	h.Write(data)
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func restore(id string, c creation) (*run, error) {
	p, err := plan.ParseWithProtocol(c.Plan, c.AgentProtocol)
	if err != nil {
		return nil, err
	}
	in, err := plan.ParseInput(c.Input)
	if err != nil {
		return nil, err
	}
	scope := p.ID
	if c.Connector != nil {
		scope = string(c.Connector)
	}
	hash, err := digest(scope, c.Input)
	if err != nil || hash != c.Digest || c.Actor == "" || !plan.ValidID(c.CommandID) || c.Created.IsZero() {
		return nil, errors.New("invalid run snapshot")
	}
	route, err := restoreConnector(p, c)
	if err != nil {
		return nil, err
	}
	t := &task{Node: kernel.Node{ID: id}, Checkpoint: executable(p.Start)}
	return &run{
		Summary: Summary{ID: id, PlanID: p.ID, Status: "running", Created: c.Created, Connector: route},
		plan:    p, input: in, digest: hash, startCommandID: c.CommandID,
		tasks: []*task{t}, byID: map[string]*task{id: t}, changed: make(chan struct{}),
	}, nil
}

func (e *Engine) start(actor, planID, commandID string, input jsontext.Value) (View, error) {
	if !plan.ValidID(planID) || !plan.ValidID(commandID) || len(input) > plan.MaxInput || input.Kind() != '{' {
		return View{}, ErrInvalid
	}
	hash, err := digest(planID, input)
	if err != nil {
		return View{}, ErrInvalid
	}
	r, _, err := e.getOrCreate(command{actor, commandID}, planID, hash, input, nil)
	if err != nil {
		return View{}, err
	}
	return e.advance(r)
}

func (e *Engine) getOrCreate(key command, planID, hash string, input, metadata jsontext.Value) (*run, bool, error) {
	return e.createRun(key, planID, hash, input, metadata, nil)
}

func (e *Engine) createRun(key command, planID, hash string, input, metadata, raw jsontext.Value) (*run, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if old := e.starts[key]; old != nil {
		if old.digest != hash || raw != nil && !old.plan.Steps[old.plan.Start].Chat {
			return nil, false, ErrConflict
		}
		return old, false, nil
	}
	if err := e.failedStarts[key]; err != nil {
		return nil, false, err
	}
	if err := e.quota.Admit(int64(len(input) + len(raw))); err != nil {
		return nil, false, err
	}
	if raw == nil {
		var err error
		raw, err = plan.Load(e.root, planID)
		if err != nil {
			return nil, false, fmt.Errorf("%w: cannot load workflow %q: %v", ErrInvalid, planID, err)
		}
	}
	c := creation{
		Plan: raw, Input: input, Actor: key.actor, CommandID: key.id,
		Digest: hash, Created: e.now().UTC(), Connector: metadata,
		AgentProtocol: agent.CurrentProtocol,
	}
	r, err := restore(home.Token(16), c)
	if err != nil {
		return nil, false, err
	}
	// Model-free plans must remain independent of the agent wire protocol.
	c.AgentProtocol = 0
	for _, step := range r.plan.Steps {
		if step.Type == "agent" {
			c.AgentProtocol = r.plan.AgentProtocol
			break
		}
	}
	r.history = new(store.Journal)
	r.history.SetQuota(e.quota)
	_, err = r.history.Append(e.root, r.ID, "run.created", c)
	if err != nil {
		if errors.Is(err, store.ErrCapacity) {
			// The reservation failed before any file was created.
			return nil, false, err
		}
		// An append error may leave a complete creation record. Reopen must
		// recover it before this command can claim another run ID.
		if e.failedStarts == nil {
			e.failedStarts = make(map[command]error)
		}
		e.failedStarts[key] = err
		return nil, false, err
	}
	r.agents = e.agents
	e.runs[r.ID], e.starts[key] = r, r
	if !r.deadline().IsZero() {
		e.reschedule()
	}
	return r, true, nil
}

func (r *run) apply(event store.Event, t transition) error {
	root := r.tasks[0]
	s := r.plan.Steps[root.StepID]
	if t.StepID != root.StepID || (r.Status != "running" && r.Status != "pending") || (r.legacyRejected && event.Type != "run.rejected") ||
		strings.HasPrefix(t.Actor, connectorActorPrefix) {
		return ErrConflict
	}
	switch event.Type {
	case "step.completed":
		if root.State != "pending" || s.Type != "branch" || (t.Next != s.OnTrue && t.Next != s.OnFalse) {
			return ErrConflict
		}
		root.Checkpoint = executable(t.Next)
	case "approval.requested":
		if root.State != "pending" || s.Type != "approval" || t.Prompt != s.Prompt {
			return ErrConflict
		}
		root.Checkpoint = Checkpoint{"waiting", s.ID, "approval"}
		root.approval = event.Seq
	case "approval.decided":
		if root.approval == 0 || t.ApprovalSeq != root.approval || t.Actor == "" || !plan.ValidID(t.CommandID) {
			return ErrConflict
		}
		switch t.Decision {
		case "approve":
			root.Checkpoint = executable(s.OnApprove)
		case "reject":
			root.Checkpoint = executable(s.ID)
			r.legacyRejected = true
		default:
			return ErrConflict
		}
		root.approval = 0
	case "run.completed":
		if root.State != "pending" || s.Type != "end" {
			return ErrConflict
		}
		root.Checkpoint = Checkpoint{"completed", s.ID, "done"}
	case "run.failed":
		if root.State != "pending" || s.Type != "branch" || t.Error == "" {
			return ErrConflict
		}
		root.Checkpoint = Checkpoint{"failed", s.ID, "done"}
	case "run.rejected":
		if !r.legacyRejected {
			return ErrConflict
		}
		root.Checkpoint = Checkpoint{"rejected", s.ID, "done"}
		r.legacyRejected = false
	default:
		return errors.New("unknown event type")
	}
	if root.Phase == "done" {
		root.Settle(event.Seq, root.State)
	}
	r.updateStatus()
	return nil
}

func (e *Engine) lookup(id string) *run { e.mu.RLock(); defer e.mu.RUnlock(); return e.runs[id] }

// Snapshot returns the entire suffix after a committed sequence.
func (e *Engine) Snapshot(id string, after int) (View, <-chan struct{}, error) {
	return e.snapshot(id, after, 0)
}

// view captures public state while the run is locked. History reads use the
// same committed prefix but can run independently of later appends.
func (r *run) view() View {
	v := View{
		Summary: r.summary(), Tasks: make([]Task, 0, len(r.tasks)),
		LastSeq: r.history.Len(), ModelAttemptsRemaining: r.remainingAttempts(),
		OutputTokensRemaining: r.remainingTokens(), ExecutionDeadline: r.deadline(),
	}
	for _, t := range r.tasks {
		public := Task{ID: t.ID, Checkpoint: t.Checkpoint, Children: slices.Clone(t.children), Join: t.join, WinnerID: t.winner}
		if t.Parent != nil {
			public.ParentID = t.Parent.ID
		}
		s := r.plan.Steps[t.StepID]
		if t.State == "sleeping" && s.Until != nil {
			public.Until = s.Until.Format(time.RFC3339Nano)
		}
		if t.approval != 0 && !t.Blocked() {
			public.Approval = &Approval{t.StepID, t.approval, s.Prompt}
		}
		if t.Phase == "review" && !t.Blocked() {
			review := t.review.Review
			public.Review = &review
		}
		if t.model != nil && !t.Blocked() {
			public.Model = t.model.preview(s, t.Phase)
		}
		public.ToolCalls = slices.Clone(t.toolCalls)
		if t.output != nil {
			text := *t.output
			public.Output = &text
			public.OutputKind = t.outputKind
		}
		if t.effect != nil {
			intent := *t.effect
			public.Effect, public.IntentSeq = &intent, t.intentSeq
		}
		v.Tasks = append(v.Tasks, public)
	}
	v.Task = v.Tasks[0]
	v.Approval = v.Task.Approval
	return v
}

func (e *Engine) List() []Summary {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]Summary, 0, len(e.runs))
	for _, r := range e.runs {
		r.mu.Lock()
		out = append(out, r.summary())
		r.mu.Unlock()
	}
	slices.SortFunc(out, func(a, b Summary) int { return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(a.ID, b.ID)) })
	return out
}
