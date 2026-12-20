package engine

import (
	"tuktuk/internal/kernel"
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

func (t *task) finish(kind, outcome string) change {
	if t.HasLiveChildren() {
		return t.complete(kind, outcome)
	}
	return t.change(kind, Checkpoint{outcome, t.StepID, "done"})
}

func (t *task) complete(kind, outcome string) change {
	c := t.change(kind, Checkpoint{"completing", t.StepID, "cleanup"})
	c.Outcome = outcome
	return c
}

func (t *task) unresolved() bool {
	return t.effect != nil || t.Phase == "infer" || t.Phase == "apply" || t.Phase == "find_apply"
}

func (r *run) cancelIntent(t *task, actor, id string) (change, bool) {
	if !policy.RecordedOperator(actor, policy.TaskCancel) || !plan.ValidID(id) || t.Terminal != 0 || r.legacyRejected || t.Blocked() {
		return change{}, false
	}
	if _, used := r.cancellations[command{actor, id}]; used {
		return change{}, false
	}
	c := t.complete("task.completing", "cancelled")
	c.Actor, c.CommandID = actor, id
	if t.unresolved() {
		// Record the stop without replacing a checkpoint needed for reconciliation.
		c.To = t.Checkpoint
	}
	return c, true
}

func (r *run) control(t *task) (change, bool) {
	if t.Terminal != 0 || t.unresolved() {
		return change{}, false
	}
	d := t.Control(t.Phase == "cleanup")
	switch d.Action {
	case kernel.Resume:
		c := t.change("parallel.join", executable(r.plan.Steps[t.StepID].NextStep))
		c.Children, c.Join, c.WinnerID = t.children, t.join, d.Winner
		return c, true
	case kernel.Cleanup:
		c := t.complete("task.completing", d.Outcome)
		if d.Winner != "" {
			c.Children, c.Join, c.WinnerID = t.children, t.join, d.Winner
		}
		return c, true
	case kernel.Finish:
		kind := d.Outcome
		if kind == "cancelled" {
			kind = "task.cancelled"
		}
		return t.change(kind, Checkpoint{d.Outcome, t.StepID, "done"}), true
	}
	return change{}, false
}
