package tui

import (
	"fmt"
	"strings"
)

func (a *console) drawTools(set func(int, string, string), n int) {
	var title, status, prompt, hints string
	var hidden bool
	p := &a.plugins
	if a.layer == "provider" {
		step := a.provider.step
		title = fmt.Sprintf("API provider   /   %d of 6", step+1)
		prompt = [...]string{"", "Account", "Base URL", "Model IDs", "Type save", "API key (hidden)"}[step]
		hidden = step == keyStep
		hints = "Enter next   Shift-Tab back   Esc cancel"
		switch step {
		case protocolStep:
			status, hints = "Up/Down choose", "Enter continue   Esc cancel"
		case providerReview:
			hints = "PgDn review   Shift-Tab back   Esc cancel"
		case keyStep:
			hints = "Enter save and refresh   Esc cancel"
		}
	} else if p.tools.active {
		title, status, prompt, hints = a.builtinHints()
	} else {
		title = "Plugins   /   " + p.mode
		hints = "PgUp/PgDn scroll   Esc back"
		switch p.mode {
		case "list":
			status = "Arrows select   Enter preview"
			hints = "b tools   i import   l live   r refresh   Esc"
		case "preview":
			if p.current.State == "enabled" {
				status = "x export"
				if p.current.Version == 1 {
					status += "   d disable"
				}
			} else {
				status = "u update   r remove"
				if p.current.Version == 1 {
					status = "e enable   " + status
				}
			}
		case "confirm":
			prompt = "Type " + p.request.verb
			hints = "PgDn review   Enter confirm   Esc cancel"
		case "export", "import", "update":
			prompt = "File"
			hints = "Enter review   Ctrl-U clear   Esc back"
		}
	}
	set(0, align("TUKTUK   /   "+title, "LOCAL", n), "1;36")
	set(1, a.rule(n), "2")
	if a.layer == "plugins" && p.mode == "list" {
		if !a.busy() && len(p.cards) == 0 {
			set(2, "No cards listed.", "")
		}
		first := max(0, min(p.index-a.room()/2, len(p.cards)-a.room()))
		for i, card := range p.cards[first:min(first+a.room(), len(p.cards))] {
			prefix, style := "  ", ""
			if first+i == p.index {
				prefix, style = "> ", "1;7;36"
			}
			set(i+2, prefix+align(card.ID, fmt.Sprintf("v%d  %s", card.Version, card.State), n-2), style)
		}
	} else {
		for i, row := range a.rows[a.scroll:min(a.scroll+a.room(), len(a.rows))] {
			set(i+2, row, "")
		}
		if a.maxScroll() > 0 {
			set(a.height-4, fmt.Sprintf("Lines %d-%d of %d   PgUp/PgDn", a.scroll+1, a.scroll+a.room(), len(a.rows)), "2")
		}
	}
	set(a.height-3, a.rule(n), "2")
	switch {
	case a.busy():
		status, hints = "Saving provider...", ""
		if a.pending.plugin != nil {
			status = "Working: " + a.pending.plugin.verb + "..."
		} else if p.tools.active {
			status, hints = "Loading plugin...", "Esc detach"
		}
	case a.notice != "":
		status = a.notice
	case prompt != "":
		text := ""
		if hidden {
			text = strings.Repeat("*", min(len(a.input), 12))
		} else {
			text = printable(a.input)
		}
		if limit := n - len(prompt) - 5; len(text) > limit {
			text = "..." + text[len(text)-limit+3:]
		}
		status = prompt + " > " + text
		a.caret, a.caretRow = len(status)+3, a.height-1
	}
	set(a.height-2, status, "1;33")
	set(a.height-1, hints, "2")
}
