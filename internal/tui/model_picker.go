package tui

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"tuktuk/internal/model"
)

func (a *console) openModels() {
	a.filter = ""
	if a.chat.loaded {
		a.presentModels()
		return
	}
	a.matches, a.index = a.matches[:0], 0
	a.refreshModels()
}

func (a *console) refreshModels() {
	fromDetails := a.layer == "setup" || a.layer == "model-info"
	a.layer, a.notice = "picker", ""
	if fromDetails {
		a.transcript()
	}
	a.load(query{kind: "models"})
}

func (a *console) showModels(accounts []model.Account) {
	a.chat.catalog.replace(accounts)
	a.checkModelTarget("")
	a.presentModels()
}

// A changed or removed binding cannot inherit the current transcript. An
// exact cached match does not activate an offline resume; only selection can.
func (a *console) checkModelTarget(account string) {
	c := &a.chat
	d := c.target
	if d.binding == "" || account != "" && d.account != account {
		return
	}
	if current, ok := a.cachedDestination(d.account, d.name, d.binding); !ok {
		c.resetSession()
		c.setDestination(destination{})
		a.transcript()
	} else if d.mode != "" {
		c.target = current
	}
}

func (a *console) presentModels() {
	a.layer, a.notice = "picker", ""
	a.chat.orderChoices()
	a.filterModels()
	if len(a.chat.choices) == 0 {
		a.layer, a.scroll = "setup", 0
		a.lines = []string{
			"No model accounts configured.", "",
			"Enter   Continue with ChatGPT", "",
			"Ctrl-N  Add an API provider here, or use /provider from chat.",
			"Chat Completions, Responses or Anthropic Messages.", "",
			"For a local provider use models.json in ~/.tuktuk or $TUKTUK_HOME (0600).",
			"Local Responses server: replace demo with its model ID.",
			`{"profile":"local","accounts":{"lab":{"mode":"local","url":"http://127.0.0.1:8080/v1","models":["demo"]}}}`,
			"", "After configuring a local provider, press Ctrl-R to refresh.",
		}
		a.rebuild()
	}
}

func (a *console) modelSheetTop() int {
	if a.height < 16 {
		return 0
	}
	return a.height - min(16, a.height*2/3)
}

func (a *console) drawModelBackdrop(set func(int, string, string), n, top int) {
	d := a.chat.target
	title := "TUKTUK   /   Chat"
	if d.binding != "" {
		title = align(title, fit(printable(d.account+" / "+d.name), n/2), n)
	}
	set(0, title, "1;36")
	set(top-1, strings.Repeat("-", n), "2;36")
	if len(a.rows) == 0 {
		set(2, "No messages yet.", "2")
		return
	}
	room := top - 2
	first := a.scroll
	if first == a.maxScroll() {
		first = max(0, len(a.rows)-room)
	}
	for i, line := range a.rows[first:min(first+room, len(a.rows))] {
		set(i+1, line, "")
	}
}

func (a *console) drawModels(set func(int, string, string), n int) {
	c := &a.chat
	top := a.modelSheetTop()
	if top > 0 {
		a.drawModelBackdrop(set, n, top)
	}
	search := printable(a.filter)
	if len(search) > n-10 {
		search = "..." + search[len(search)-(n-13):]
	}
	set(a.height-2, "Search > "+search, "1;36")
	a.caret = 12 + len(search)
	a.caretRow = a.height - 1
	if a.busy() {
		set(top, "TUKTUK   /   Models", "1;36")
		status := "Finding models..."
		if a.pending.kind == "login" {
			status = "Reading account settings..."
		}
		set(top+2, status, "2")
		set(a.height-1, "Esc cancel", "2")
		return
	}
	count := len(a.matches)
	if count == 0 {
		title, status := "TUKTUK   /   Models", "No matches. Try a model ID or account."
		if a.notice != "" {
			title, status = a.notice, "Use Ctrl-R to try again."
		}
		set(top, title, "1;36")
		set(top+2, status, "33")
		set(a.height-1, "^N add provider  ^U clear  ^R refresh  Esc", "2")
		return
	}
	selected := c.choices[a.matches[a.index]]
	header, style := "TUKTUK   /   Models", "1;36"
	if len(c.recent) != 0 {
		header = "Models   /   Recent first"
	}
	willReset := selected.binding != "" && selected.modelKey() != c.target.modelKey() && len(c.messages) > 0
	switch {
	case a.notice != "":
		header, style = a.notice, "33"
	case willReset:
		header, style = "Switch starts a new chat", "33"
	}
	set(top, align(header, fmt.Sprintf("%d / %d", a.index+1, count), n), style)
	room := a.height - top - 6
	first := max(0, min(a.index-room/2, count-room))
	for i, idx := range a.matches[first:min(first+room, count)] {
		d := c.choices[idx].destination
		prefix, style := "  ", ""
		if first+i == a.index {
			prefix, style = "> ", "1;7;36"
		}
		if d.binding != "" && d.modelKey() == c.target.modelKey() {
			prefix += "* "
		} else {
			prefix += "  "
		}
		name := printable(d.name)
		if d.label != "" && d.label != d.name {
			name = printable(d.label) + "  " + name
		}
		if d.binding == "" {
			name = "[" + name + "]"
		}
		badge := fit(printable(d.account), n/3)
		if slices.Contains(c.order[:len(c.recent)], idx) {
			badge = fit(badge, n/3-9) + " / recent"
		}
		set(top+1+i, prefix+align(name, badge, n-4), style)
	}
	hints := "Enter select   ^N add   ^R refresh   Esc"
	if n >= 74 {
		hints = "Arrows move   Tab details   Enter   ^N add provider   ^R refresh   Esc"
	}
	if selected.binding == "" {
		hints = "Arrows   Ctrl-R refresh   Esc back"
		if selected.canLogin() {
			hints = "Enter sign in   Ctrl-R refresh   Esc back"
		}
		set(a.height-4, selected.account+" / "+selected.name, "33")
	} else {
		summary, clipped := selected.summary(n)
		for i, line := range summary {
			set(a.height-5+i, line, "2")
		}
		if clipped {
			hints = "Enter full review   Ctrl-R refresh   Esc"
		}
	}
	set(a.height-1, hints, "2")
}

func (d destination) canLogin() bool {
	return d.binding == "" && d.mode == "chatgpt" && d.name != "disabled"
}

func (d destination) summary(n int) ([3]string, bool) {
	lines := [3]string{
		d.account + " / " + d.name + "   -   " + billingMode(d.mode),
		"Identity     " + d.identity,
		"Destination  " + model.Endpoint(d.mode, d.url),
	}
	for _, line := range lines {
		if len(printable(line)) > n {
			return lines, true
		}
	}
	return lines, false
}

func (a *console) editModelFilter(k key) {
	switch k.name {
	case "backspace":
		if a.filter == "" {
			return
		}
		_, size := utf8.DecodeLastRuneInString(a.filter)
		a.filter = a.filter[:len(a.filter)-size]
	case "\x15":
		if a.filter == "" {
			return
		}
		a.filter = ""
	default:
		if k.text == "" || !utf8.ValidString(k.text) || len(a.filter)+len(k.text) > 256 {
			return
		}
		a.filter += k.text
	}
	if a.layer == "picker" {
		a.filterModels()
	}
}

func (a *console) filterModels() {
	a.index, a.matches = 0, a.matches[:0]
	c := &a.chat
	target := c.target.modelKey()
	terms := strings.Fields(strings.ToLower(a.filter))
choices:
	for _, i := range c.order {
		d := c.choices[i]
		for _, term := range terms {
			if !strings.Contains(d.search, term) {
				continue choices
			}
		}
		if d.binding != "" && d.modelKey() == target {
			a.index = len(a.matches)
		}
		a.matches = append(a.matches, i)
	}
}

func (a *console) pickModel(k key) {
	a.notice = ""
	switch k.name {
	case "\x12":
		a.refreshModels()
	case "pgup", "pgdn":
		step := a.height - a.modelSheetTop() - 6
		if k.name == "pgup" {
			step = -step
		}
		a.index = min(max(0, len(a.matches)-1), max(0, a.index+step))
	case "up", "down", "home", "end":
		a.move(k.name)
	case "enter", "\t":
		if len(a.matches) == 0 {
			return
		}
		d := a.chat.choices[a.matches[a.index]].destination
		if d.binding == "" {
			if k.name == "enter" && d.canLogin() {
				a.load(query{kind: "login", id: d.account})
			}
			return
		}
		summary, clipped := d.summary(a.width - 5)
		if k.name == "enter" && !clipped {
			a.selectModel()
			return
		}
		a.layer, a.scroll = "model-info", 0
		a.lines = summary[:]
		if d.mode == "chatgpt" {
			a.lines = append(a.lines, "Manage usage: https://chatgpt.com/settings/usage")
		}
		if d.modelKey() != a.chat.target.modelKey() && a.chat.target.binding != "" && (len(a.chat.messages) > 0 || len(a.chat.entries) > 0) {
			a.lines = append(a.lines, "Switching starts a new chat.")
		}
		a.rebuild()
	default:
		a.editModelFilter(k)
	}
}

func (a *console) selectModel() {
	c := &a.chat
	d := c.choices[a.matches[a.index]].destination
	if d.binding == "" {
		return
	}
	if c.draftSource.binding != "" && c.draft != "" && d.modelKey() != c.draftSource {
		a.notice = "This draft can only use its original model account. Clear the draft to switch."
		return
	}
	if c.target.binding != "" && d.modelKey() != c.target.modelKey() {
		c.resetSession()
	}
	c.setDestination(d)
	c.remember(d)
	a.openChat()
}
