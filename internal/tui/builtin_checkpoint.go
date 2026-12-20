package tui

import (
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
)

func (a *console) applyBuiltinCheckpoint() {
	b, c := &a.plugins.tools, &a.chat
	p := b.page.Checkpoint
	if c.draft != "" {
		a.notice = "Finish or clear the current draft before applying the checkpoint."
		return
	}
	if !plan.ValidID(p.ID) || !plan.ValidID(p.Account) || !plan.ValidModelName(p.Model) || !model.ValidBinding(p.Binding) ||
		(b.page.Context == "" && (len(p.Messages) == 0 || len(p.Messages)%2 != 0)) ||
		(b.page.Context != "" && len(p.Messages) != 0) {
		a.notice = "Invalid checkpoint. The current chat is unchanged."
		return
	}
	var draft string
	if b.page.Context != "" {
		draft = "Context:\n" + b.page.Context
		if len(encoded([]string{draft})) > plan.MaxModelPromptBytes {
			a.notice = "Context would exceed 16 KiB."
			return
		}
	}
	d, ready := a.cachedDestination(p.Account, p.Model, p.Binding)
	if !ready {
		d = destination{account: p.Account, name: p.Model, binding: p.Binding}
	}
	c.resetSession()
	c.setDestination(d)
	c.messages, c.draftSource = p.Messages, modelKey{}
	if draft != "" {
		c.replaceDraft(0, 0, draft)
		c.draftSource = d.modelKey()
	} else if !p.Fork {
		c.runID = p.ID
	}
	fork := p.Fork
	*b = builtinPanel{}
	a.openChat()
	switch {
	case !ready:
		a.notice = "Read-only / Ctrl-P to select the original model"
	case draft != "":
		a.notice = "Context ready on the original model / nothing sent"
	case fork:
		a.notice = "Branch ready / next send creates a new run"
	}
}
