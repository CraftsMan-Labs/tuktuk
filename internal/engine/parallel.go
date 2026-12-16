package engine

import (
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

func childID(entry string) string { return "c-" + entry }

func (t *task) spawn(s plan.Step) change {
	c := t.change("parallel.spawn", Checkpoint{"waiting", s.ID, "join"})
	c.Children = make([]string, 0, len(s.Children))
	for _, entry := range s.Children {
		c.Children = append(c.Children, childID(entry))
	}
	c.Join = s.Join
	return c
}

func (t *task) hasLiveChildren() bool {
	for _, child := range t.owned {
		if child.terminal == 0 {
			return true
		}
	}
	return false
}

func (t *task) finish(kind, outcome string) change {
	if t.hasLiveChildren() {
		return t.complete(kind, outcome)
	}
	return t.change(kind, Checkpoint{outcome, t.StepID, "done"})
}

func (t *task) complete(kind, outcome string) change {
	c := t.change(kind, Checkpoint{"completing", t.StepID, "cleanup"})
	c.Outcome = outcome
	return c
}

// Join dependencies belong to the current fork only. Historical children still
// belong to this task for cleanup and cancellation, even after an any join.
func (r *run) joinState(t *task) (first, failure *task, allDone bool) {
	allDone = true
	for _, id := range t.children {
		child := r.byID[id]
		if child.terminal == 0 {
			allDone = false
			continue
		}
		if first == nil || child.terminal < first.terminal {
			first = child
		}
		if child.State != "completed" && (failure == nil || child.terminal < failure.terminal) {
			failure = child
		}
	}
	return
}

// A fail-fast trigger is implied by the committed child outcome even before
// the controller writes its cleanup intent. No sibling may commit in that gap.
func (r *run) blocked(t *task) bool {
	for p := t; p != nil; p = p.parent {
		if p.stopping {
			return true
		}
		if p.Phase == "join" && p.join == "failFast" {
			if _, failure, _ := r.joinState(p); failure != nil {
				return true
			}
		}
	}
	return false
}

func (r *run) cancelIntent(t *task, actor, id string) (change, bool) {
	if !policy.Check(actor, "task:cancel", r.ID).Allowed || !plan.ValidID(id) || t.terminal != 0 || r.legacyRejected || r.blocked(t) {
		return change{}, false
	}
	if _, used := r.cancellations[command{actor, id}]; used {
		return change{}, false
	}
	c := t.complete("task.completing", "cancelled")
	c.Actor, c.CommandID = actor, id
	if t.effect != nil || t.Phase == "infer" || t.Phase == "apply" {
		// Record the stop without replacing a checkpoint needed for reconciliation.
		c.To = t.Checkpoint
	}
	return c, true
}

func (r *run) control(t *task) (change, bool) {
	if t.terminal != 0 || t.effect != nil || t.Phase == "infer" || t.Phase == "apply" {
		return change{}, false
	}
	for p := t.parent; p != nil; p = p.parent {
		if p.stopping {
			if t.hasLiveChildren() {
				return change{}, false
			}
			return t.change("task.cancelled", Checkpoint{"cancelled", t.StepID, "done"}), true
		}
	}
	if r.blocked(t.parent) {
		return change{}, false
	}
	if t.stopping && t.Phase != "cleanup" {
		return t.complete("task.completing", t.outcome), true
	}
	switch t.Phase {
	case "join":
		first, failure, allDone := r.joinState(t)
		if t.join == "failFast" && failure != nil {
			c := t.complete("task.completing", failure.State)
			c.Children, c.Join, c.WinnerID = t.children, t.join, failure.id
			return c, true
		}
		if !allDone && (t.join != "any" || first == nil) {
			return change{}, false
		}
		c := t.change("parallel.join", executable(r.plan.Steps[t.StepID].NextStep))
		c.Children, c.Join = t.children, t.join
		if t.join == "any" {
			c.WinnerID = first.id
		}
		return c, true
	case "cleanup":
		if !t.hasLiveChildren() {
			kind := t.outcome
			if kind == "cancelled" {
				kind = "task.cancelled"
			}
			return t.change(kind, Checkpoint{t.outcome, t.StepID, "done"}), true
		}
	}
	return change{}, false
}
