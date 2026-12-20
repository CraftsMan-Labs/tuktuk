package engine

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"tuktuk/internal/agent"
	"tuktuk/internal/plan"
)

// A completed chat run is an immutable checkpoint: the pinned prompt already
// contains every earlier turn. Resuming never replays a command or a grant.
type SessionSummary struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	Account string    `json:"account"`
	Model   string    `json:"model"`
	Title   string    `json:"title"`
	Turns   int       `json:"turns"`
}

type Session struct {
	SessionSummary
	Binding   string              `json:"binding"`
	Messages  []string            `json:"messages"`
	ToolCalls []agent.Observation `json:"toolCalls,omitempty"`
}

type Activity struct {
	ID       string `json:"id"`
	TaskID   string `json:"taskId"`
	PlanID   string `json:"planId"`
	StepID   string `json:"stepId"`
	Phase    string `json:"phase"`
	Decision bool   `json:"decision"`
}

type PageResult[T any] struct {
	Items []T  `json:"items"`
	More  bool `json:"more"`
}

// Copy pointers while holding the registry lock; never sort, scan text or
// wait for a particular task under it. Created and ID are immutable.
func (e *Engine) workspaceRuns(chatOnly bool) []*run {
	e.mu.RLock()
	var runs []*run
	for _, r := range e.runs {
		if !chatOnly || r.PlanID == "chat" {
			runs = append(runs, r)
		}
	}
	e.mu.RUnlock()
	slices.SortFunc(runs, func(a, b *run) int { return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(a.ID, b.ID)) })
	return runs
}

func (r *run) session() (Session, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fault != nil || r.Status != "completed" || r.PlanID != "chat" || r.Connector != nil || len(r.tasks) != 1 || r.tasks[0].output == nil {
		return Session{}, false
	}
	s := r.plan.Steps[r.plan.Start]
	if !s.Chat || s.ID != "ask" || s.NextStep != "done" || len(r.plan.Steps) != 2 || r.plan.Steps["done"].Type != "end" || len(r.input) != 1 || r.input["chat"] == nil {
		return Session{}, false
	}
	// An earlier paused attempt can have a different binding. Only the last
	// authorized attempt produced the recorded output, including after replay.
	var last ModelRequest
	for _, c := range r.modelCommands {
		if c.Seq > last.Seq {
			last = c
		}
	}
	if last.Binding == "" {
		return Session{}, false
	}
	messages := plan.ChatMessages(s.Prompt)
	if len(messages) == 0 {
		return Session{}, false
	}
	title := strings.TrimSpace(messages[len(messages)-1])
	if len(title) > 100 {
		end := 100
		for !utf8.RuneStart(title[end]) {
			end--
		}
		title = title[:end] + "…"
	}
	return Session{
		SessionSummary: SessionSummary{ID: r.ID, Created: r.Created, Account: s.Account, Model: s.Model, Title: strings.Join(strings.Fields(title), " "), Turns: len(messages)/2 + 1},
		Binding:        last.Binding, Messages: append(messages, *r.tasks[0].output),
		ToolCalls: slices.Clone(r.tasks[0].toolCalls),
	}, true
}

func (e *Engine) Session(id string) (Session, error) {
	if r := e.lookup(id); r != nil {
		if s, ok := r.session(); ok {
			return s, nil
		}
	}
	return Session{}, ErrMissing
}

func matchesText(needle string, fields ...string) bool {
	if needle == "" {
		return true
	}
	for _, field := range fields {
		if strings.Contains(strings.ToLower(field), needle) {
			return true
		}
	}
	return false
}

func (e *Engine) Sessions(search string, offset, limit int) PageResult[SessionSummary] {
	var page PageResult[SessionSummary]
	needle := strings.ToLower(strings.TrimSpace(search))
	for _, r := range e.workspaceRuns(true) {
		s, ok := r.session()
		if !ok || !matchesText(needle, s.ID, s.Account, s.Model) && !matchesText(needle, s.Messages...) {
			continue
		}
		if offset > 0 {
			offset--
			continue
		}
		if len(page.Items) == limit {
			page.More = true
			break
		}
		page.Items = append(page.Items, s.SessionSummary)
	}
	return page
}

// Activity carries navigation targets only. Clients must load a fresh task
// preview, including its current sequence and evidence, before any decision.
func (e *Engine) Activity(search string, offset, limit int, decisionsOnly bool) PageResult[Activity] {
	var page PageResult[Activity]
	needle := strings.ToLower(strings.TrimSpace(search))
	for _, r := range e.workspaceRuns(false) {
		r.mu.Lock()
		if r.fault == nil && (r.Status == "running" || r.Status == "pending") {
			for _, t := range r.tasks {
				// A cancelled write may still require manual reconciliation.
				if t.Phase == "done" || t.Blocked() && t.Phase != "reconcile" {
					continue
				}
				decision := false
				switch t.Phase {
				case "approval", "review", "reconcile", "model", "workspace", "answer", "find":
					decision = true
				}
				if decisionsOnly && !decision || !matchesText(needle, r.ID, r.PlanID, t.ID, t.StepID, t.Phase) {
					continue
				}
				if offset > 0 {
					offset--
					continue
				}
				if len(page.Items) == limit {
					page.More = true
					break
				}
				page.Items = append(page.Items, Activity{r.ID, t.ID, r.PlanID, t.StepID, t.Phase, decision})
			}
		}
		r.mu.Unlock()
		if page.More {
			break
		}
	}
	return page
}
