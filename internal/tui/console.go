package tui

import (
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/plan"
)

type console struct {
	renderer
	caretRow, lastCaretRow int
	browser                workspaceBrowser
	api                    api
	ctx                    context.Context
	pending                query
	cancel                 context.CancelFunc
	results                <-chan update
	width, height          int
	plain                  bool
	previous               []string
	caret, lastCaret       int
	screen, layer, notice  string
	runs                   []engine.Summary
	plans                  []string
	matches                []int
	index                  int
	filter                 string
	view                   engine.View
	task                   int
	history                bool
	lines, rows            []string
	scroll                 int
	input, signal, key     string
	action                 *action
	chat                   conversation
	findScope              string
	findScopeInvalid       bool
	provider               providerForm
	plugins                pluginPanel
	omtStyle               omtStyle
}

func (a *console) loop(ctx context.Context, keys <-chan key, resize <-chan os.Signal, out io.Writer) error {
	a.ctx = ctx
	defer a.stopRequest()
	a.openChat()
	widgets := a.api.watchWidgets(ctx)
	for {
		if err := a.draw(out); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-resize:
			w, h, err := dimensions()
			if err != nil {
				return err
			}
			a.width, a.height, a.previous = w, h, nil
			if a.screen == "chat" && (a.layer == "" || a.layer == "picker") {
				a.transcript()
			} else if a.plugins.tools.active && (a.plugins.mode == "catalog" || a.plugins.mode == "bundles" || a.plugins.mode == "tool" || a.plugins.mode == "workspace") {
				a.builtinMenu(true)
			} else {
				a.scroll = 0
				a.rebuild()
			}
		case cards := <-widgets:
			a.plugins.live = cards
			if a.layer == "plugins" && a.plugins.mode == "live" {
				a.showLiveCards()
			} else if a.screen == "detail" && a.layer == "" {
				a.rebuild()
			}
		case <-a.plugins.tools.refresh:
			a.plugins.tools.refresh = nil
			a.runBuiltinHome()
		case u := <-a.results:
			a.receive(u)
		case k, ok := <-keys:
			if !ok || a.handle(k) {
				return nil
			}
		}
	}
}

func (a *console) selected() engine.Task { return a.view.Tasks[a.task] }
func (a *console) live() bool            { return a.view.Status == "running" || a.view.Status == "pending" }
func (a *console) busy() bool            { return a.results != nil && a.pending.kind != "watch" }
func (a *console) overlay(name string) {
	a.stopRequest()
	a.layer, a.input, a.notice = name, "", ""
	a.action, a.lines, a.rows, a.scroll = nil, nil, nil, 0
}
func (a *console) closeLayer() {
	if a.layer == "filter" {
		a.filter = ""
		a.filterList("")
	}
	a.overlay("")
	a.rebuild()
	if a.screen == "detail" && !a.history {
		a.watch()
	}
}

func (a *console) filterList(keep string) {
	a.index = 0
	a.matches = a.matches[:0]
	needle := strings.ToLower(a.filter)
	if a.screen == "plans" {
		for i, p := range a.plans {
			if strings.Contains(strings.ToLower(p), needle) {
				a.matches = append(a.matches, i)
			}
		}
		return
	}
	for i, r := range a.runs {
		if needle == "" || strings.Contains(strings.ToLower(r.PlanID), needle) || strings.Contains(r.Status, needle) || strings.Contains(r.ID, needle) {
			if r.ID == keep {
				a.index = len(a.matches)
			}
			a.matches = append(a.matches, i)
		}
	}
}

func (a *console) move(name string) bool {
	var pos *int
	var last int
	if a.layer == "plugins" || a.layer == "help" || a.layer == "confirm" || a.screen == "detail" || a.screen == "chat" && a.layer != "picker" {
		pos, last = &a.scroll, a.maxScroll()
	} else {
		pos, last = &a.index, max(0, len(a.matches)-1)
	}
	switch name {
	case "up", "k":
		*pos--
	case "down", "j":
		*pos++
	case "pgup":
		*pos -= a.room()
	case "pgdn", " ":
		*pos += a.room()
	case "home", "g":
		*pos = 0
	case "end", "G":
		*pos = last
	default:
		return false
	}
	*pos = min(last, max(0, *pos))
	return true
}

func (a *console) edit(k key) {
	switch k.name {
	case "enter":
		a.submitInput()
		return
	case "backspace":
		_, size := utf8.DecodeLastRuneInString(a.input)
		a.input = a.input[:len(a.input)-size]
	case "\x15":
		a.input = ""
	case "oversize":
		a.notice = "Paste too large"
		return
	default:
		if k.text == "" {
			return
		}
		if len(a.input)+len(k.text) > plan.MaxInput || !utf8.ValidString(k.text) {
			a.notice = "Input too large or invalid UTF-8"
			return
		}
		a.input += k.text
	}
	a.notice = ""
	if a.layer == "filter" {
		a.filter = a.input
		a.filterList("")
	}
}

func (a *console) handle(k key) bool {
	if a.screen != "chat" || a.layer == "picker" || a.layer == "sessions" || a.layer == "activity" || a.layer == "model-info" || a.layer == "chat-consent" || a.chatSheet() {
		switch k.name {
		case "wheel-up":
			k.name = "up"
		case "wheel-down":
			k.name = "down"
		}
	}
	name := k.name
	if name == "\x03" || name == "\x04" || name == "\x1a" {
		return true
	}
	if a.screen == "chat" && a.layer == "" && a.findActive() {
		if name == "esc" || a.height >= 10 && a.width >= 48 {
			a.findKey(k)
		}
		return name == "q" && (a.height < 10 || a.width < 48)
	}
	if a.height < 10 || a.width < 48 {
		return name == "q"
	}
	if a.layer == "plugins" {
		a.pluginKey(k)
		return false
	}
	if a.layer == "" && !a.busy() && a.omtStyle.key != "" && name == a.omtStyle.key && !(a.screen == "chat" && (name == "\x07" || name == "\x1d")) {
		a.openOMT("")
		return false
	}
	if a.layer == "" && !a.busy() && (name == "\x02" || a.screen != "chat" && name == "p") {
		a.openPlugins()
		return false
	}
	if a.screen == "chat" {
		return a.chatKey(k)
	}
	if a.busy() {
		if name == "esc" && a.pending.kind != "submit" {
			a.stopRequest()
			a.notice = "Paused  /  r refresh"
		}
		return name == "q"
	}
	if a.layer != "" {
		if name == "esc" {
			a.closeLayer()
			return false
		}
		if a.layer == "help" {
			if name == "?" || name == "q" {
				a.closeLayer()
			} else {
				a.move(name)
			}
		} else if a.layer == "confirm" {
			a.confirm(k)
		} else {
			a.edit(k)
		}
		return false
	}
	if name == "q" {
		return true
	}
	if a.move(name) {
		return false
	}
	a.notice = ""
	switch name {
	case "?":
		a.overlay("help")
		a.rebuild()
	case "r":
		if a.screen == "detail" {
			a.history = false
			a.page(max(0, a.view.LastSeq-pageSize))
		} else {
			a.load(query{kind: a.screen})
		}
	case "esc", "left":
		if a.screen != "detail" && a.filter != "" {
			a.filter = ""
			a.filterList("")
		} else if a.screen != "runs" {
			a.load(query{kind: "runs"})
		} else {
			a.openChat()
		}
	case "n":
		a.load(query{kind: "plans"})
	default:
		if a.screen == "detail" {
			a.detailKey(name)
			return false
		}
		if name == "/" {
			a.overlay("filter")
			a.input = a.filter
		}
		if (name == "enter" || name == "right") && len(a.matches) > 0 {
			if a.screen == "plans" {
				a.overlay("start")
			} else {
				a.history = false
				a.load(query{kind: "page", id: a.runs[a.matches[a.index]].ID})
			}
		}
	}
	return false
}

func (a *console) confirm(k key) {
	cmd := a.action
	if !a.typedApproval(k, cmd.verb) {
		return
	}
	id := a.view.ID
	if cmd.path == "runs" {
		id = ""
	}
	a.overlay("")
	a.rebuild()
	a.load(query{kind: "submit", command: cmd, id: id})
}

func (a *console) typedApproval(k key, verbs ...string) bool {
	if k.name == "paste" || k.name == "oversize" {
		a.input = ""
		a.notice = "Type the confirmation yourself"
		return false
	}
	if k.name == "pgup" || k.name == "pgdn" || k.name == "up" || k.name == "down" || k.name == "end" || k.name == "home" || k.name == " " {
		a.notice = ""
		a.move(k.name)
		return false
	}
	if a.scroll < a.maxScroll() {
		a.notice = "Scroll to the end before confirming"
		return false
	}
	a.notice = ""
	switch k.name {
	case "enter":
		if !slices.Contains(verbs, a.input) {
			a.notice = "Confirmation does not match"
			a.input = ""
			return false
		}
		a.input = ""
		return true
	case "backspace", "\x15":
		a.input = ""
	default:
		if len(a.input) < 16 {
			a.input += k.text
		}
	}
	return false
}

func (a *console) detailKey(name string) {
	t := a.selected()
	switch name {
	case "\t", "backtab":
		d := 1
		if name == "backtab" {
			d = -1
		}
		a.task = (a.task + d + len(a.view.Tasks)) % len(a.view.Tasks)
		a.scroll = 0
		a.rebuild()
	case "[", "]":
		events := a.view.Events
		if len(events) == 0 {
			return
		}
		after := events[0].Seq - 1
		if name == "[" {
			after = max(0, after-pageSize)
		} else {
			after = min(max(0, a.view.LastSeq-pageSize), after+pageSize)
		}
		a.history = after+pageSize < a.view.LastSeq
		a.page(after)
	case "c":
		if a.live() && t.Phase != "done" {
			a.decide("cancel")
		}
	case "a":
		a.decide("approve")
	case "x":
		a.decide("reject")
	case "e":
		if t.Review != nil && t.Review.AllowEdit {
			a.overlay("edit")
		}
	case "s":
		if t.Phase == "signal" {
			a.overlay("signal")
		}
	case "f":
		if t.Phase == "find" {
			a.recoverFind()
		}
	case "m":
		if t.Phase == "model" && t.Model != nil {
			a.load(query{kind: "models"})
		}
	case "v":
		if (t.Phase == "answer" || t.Phase == "workspace") && t.Model != nil && t.Model.Agent != nil {
			p := t.Model.Agent
			if p.Turn >= p.MaxTurns || a.view.ModelAttemptsRemaining != nil && *a.view.ModelAttemptsRemaining == 0 {
				a.notice = "No revision attempts left"
				return
			}
			a.overlay("revise")
		}
	case "y", "u":
		if t.Phase != "reconcile" || t.Effect == nil {
			return
		}
		verb := "applied"
		if name == "u" {
			verb = "notApplied"
		}
		cmd := engine.ResolveRequest{TaskID: t.ID, IntentSeq: t.IntentSeq, Resolution: verb, CommandID: home.Token(16)}
		a.review(verb, "runs/"+a.view.ID+"/resolve", cmd.CommandID, cmd, "Verify the write at the receiver first. No retry.", encoded(t.Effect))
	}
}
