// Package engine owns every state transition. The journal is the only durable state.
package engine

import (
	"cmp"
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

	"tuktuk/internal/connector"
	"tuktuk/internal/deployment"
	"tuktuk/internal/effect"
	"tuktuk/internal/home"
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
	root         *os.Root
	mu           sync.RWMutex
	runs         map[string]*run
	starts       map[command]*run
	failedStarts map[command]error
	now          func() time.Time
	wake         chan struct{}
}

type creation struct {
	Plan      jsontext.Value `json:"plan"`
	Input     jsontext.Value `json:"input"`
	Actor     string         `json:"actor"`
	CommandID string         `json:"commandId"`
	Digest    string         `json:"digest"`
	Created   time.Time      `json:"created"`
	Connector jsontext.Value `json:"connector,omitzero"`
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
	Task     Task          `json:"task"`
	Tasks    []Task        `json:"tasks"`
	Approval *Approval     `json:"approval,omitempty"`
	Events   []store.Event `json:"events"`
}

type run struct {
	mu sync.Mutex
	Summary
	plan           *plan.Plan
	input          plan.Input
	digest         string
	tasks          []*task
	byID           map[string]*task
	legacyRejected bool
	events         []store.Event
	changed        chan struct{}
	draining       chan struct{}
	fault          error
	modern         bool
	receipts       map[string]receipt
	cancellations  map[command]struct{}
	resolutions    map[command]struct{}
	reviewCommands map[command]struct{}
	modelCommands  map[command]ModelRequest
	activeModel    *task
	startCommandID string
}

func Open(root *os.Root) (*Engine, error) {
	return open(root, time.Now)
}

func open(root *os.Root, now func() time.Time) (*Engine, error) {
	if _, err := deployment.Current(); err != nil {
		return nil, err
	}
	if err := home.Dir(root, "workflows"); err != nil {
		return nil, err
	}
	logs, err := store.Load(root)
	if err != nil {
		return nil, err
	}
	e := &Engine{root: root, runs: make(map[string]*run), starts: make(map[command]*run), now: now, wake: make(chan struct{}, 1)}
	for id, events := range logs {
		if len(events) == 0 || events[0].Type != "run.created" {
			return nil, errors.New("missing creation event")
		}
		var c creation
		if err := json.Unmarshal(events[0].Payload, &c, json.RejectUnknownMembers(true)); err != nil {
			return nil, err
		}
		r, err := restore(id, c)
		if err != nil {
			return nil, err
		}
		key := command{c.Actor, c.CommandID}
		if e.starts[key] != nil {
			return nil, errors.New("duplicate start command")
		}
		r.events = events[:1]
		for _, event := range events[1:] {
			if event.Type == "task.transition" {
				if err := r.replay(event); err != nil {
					return nil, fmt.Errorf("run %s event %d: %w", id, event.Seq, err)
				}
				continue
			}
			if r.modern {
				return nil, errors.New("legacy event after task transition")
			}
			if r.Connector != nil {
				return nil, errors.New("legacy event on connector run")
			}
			var t transition
			if err := json.Unmarshal(event.Payload, &t, json.RejectUnknownMembers(true)); err != nil {
				return nil, err
			}
			if err := r.apply(event, t); err != nil {
				return nil, fmt.Errorf("run %s event %d: %w", id, event.Seq, err)
			}
		}
		e.runs[id] = r
		e.starts[key] = r
	}
	registry, gates, err := effect.LoadGrants(root)
	if err != nil {
		return nil, err
	}
	for _, r := range e.runs {
		if err := e.refreshReviews(r, registry, gates); err != nil {
			return nil, err
		}
	}
	for _, r := range e.runs {
		if err := e.settle(r); err != nil {
			return nil, err
		}
	}
	return e, nil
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
	p, err := plan.Parse(c.Plan)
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
	t := &task{id: id, Checkpoint: executable(p.Start)}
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
	e.mu.Lock()
	defer e.mu.Unlock()
	if old := e.starts[key]; old != nil {
		if old.digest != hash {
			return nil, false, ErrConflict
		}
		return old, false, nil
	}
	if err := e.failedStarts[key]; err != nil {
		return nil, false, err
	}
	raw, err := plan.Load(e.root, planID)
	if err != nil {
		return nil, false, fmt.Errorf("%w: cannot load workflow %q: %v", ErrInvalid, planID, err)
	}
	c := creation{raw, input, key.actor, key.id, hash, e.now().UTC(), metadata}
	r, err := restore(home.Token(16), c)
	if err != nil {
		return nil, false, err
	}
	event, err := store.Append(e.root, r.ID, nil, "run.created", c)
	if err != nil {
		// An append error may leave a complete creation record. Reopen must
		// recover it before this command can claim another run ID.
		if e.failedStarts == nil {
			e.failedStarts = make(map[command]error)
		}
		e.failedStarts[key] = err
		return nil, false, err
	}
	r.events = []store.Event{event}
	e.runs[r.ID], e.starts[key] = r, r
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
		root.terminal = event.Seq
	}
	r.updateStatus()
	r.events = append(r.events, event)
	return nil
}

func (e *Engine) lookup(id string) *run { e.mu.RLock(); defer e.mu.RUnlock(); return e.runs[id] }

// Capture the committed prefix and its wake-up channel under the same lock,
// so even a slow reader can resume without a missed event.
func (e *Engine) Snapshot(id string, after int) (View, <-chan struct{}, error) {
	r := e.lookup(id)
	if r == nil {
		return View{}, nil, ErrMissing
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if after < 0 || after > len(r.events) {
		return View{}, nil, ErrInvalid
	}
	return r.view(after), r.changed, r.fault
}

func (r *run) view(after int) View {
	v := View{Summary: r.summary(), Tasks: make([]Task, 0, len(r.tasks)), Events: slices.Clone(r.events[after:])}
	for i := range v.Events {
		v.Events[i].Payload = v.Events[i].Payload.Clone()
	}
	for _, t := range r.tasks {
		public := Task{ID: t.id, Checkpoint: t.Checkpoint, Children: slices.Clone(t.children), Join: t.join, WinnerID: t.winner}
		if t.parent != nil {
			public.ParentID = t.parent.id
		}
		s := r.plan.Steps[t.StepID]
		if t.State == "sleeping" && s.Until != nil {
			public.Until = s.Until.Format(time.RFC3339Nano)
		}
		if t.approval != 0 && !r.blocked(t) {
			public.Approval = &Approval{t.StepID, t.approval, s.Prompt}
		}
		if t.Phase == "review" && !r.blocked(t) {
			review := t.review.Review
			public.Review = &review
		}
		if t.Phase == "model" && !r.blocked(t) {
			public.Model = &ModelPreview{
				Account: s.Account, Model: s.Model, Prompt: s.Prompt, Seq: t.model.seq,
				Binding: t.model.lockedBinding, Warning: t.model.warning,
			}
		}
		if t.output != nil {
			text := *t.output
			public.Output = &text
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
