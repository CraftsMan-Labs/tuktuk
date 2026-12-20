package tui

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"tuktuk/internal/builtin"
	"tuktuk/internal/plan"
)

type builtinPanel struct {
	active, fromCards, fromWorkspace, wantWorkspace bool
	workspaceFromCatalog, wantAlias                bool
	items                                          []builtin.Info
	selected, index, bundle, workspaceIndex, scroll int
	page                                           builtin.Page
	verb, returnMode, distribution, workspaceQuery string
	request                                        builtin.Request
	refresh                                        <-chan time.Time
	commands                                       []omtCommand
}

func (s api) fetchBuiltin(ctx context.Context, q query, u *update) error {
	const path = "plugins/builtins"
	if q.kind == "catalog" {
		return s.readUI(ctx, path, &u.tools)
	}
	endpoint := path + "/distribution"
	var dest any = &u.tools
	body := []byte(nil)
	if q.kind == "distribution" {
		body = q.command.body
	} else {
		if !plan.ValidID(q.id) {
			return errors.New("Invalid plugin ID")
		}
		endpoint = path + "/" + q.id
		if q.kind == "permission" {
			endpoint += "/permission"
			body = q.command.body
		} else {
			endpoint += "/run"
			body, dest = []byte(encoded(q.tool)), &u.toolPage
		}
	}
	res, err := s.openPath(ctx, endpoint, body, false, "")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 422:
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return errors.New(strings.TrimSpace(string(msg)))
	case 403:
		return errors.New("Access denied. Refresh the plugin list and review permissions.")
	}
	return pluginResponse(res, dest)
}

func (a *console) openBuiltins() {
	fromCards := a.layer == "plugins"
	scroll := a.scroll
	if fromCards {
		scroll = a.plugins.tools.scroll
	}
	a.overlay("plugins")
	a.plugins.tools = builtinPanel{active: true, fromCards: fromCards, scroll: scroll}
	a.builtinList()
}

func (a *console) builtinList() {
	b := &a.plugins.tools
	b.page, b.request, b.refresh = builtin.Page{}, builtin.Request{}, nil
	a.pluginPage("catalog")
	a.load(query{kind: "catalog"})
}

func (a *console) runBuiltinHome() {
	b := &a.plugins.tools
	b.refresh = nil
	a.load(query{kind: "tool", id: b.items[b.selected].ID, tool: builtin.Request{Op: "open"}})
}

func (a *console) builtinResult(q query, u update) {
	b := &a.plugins.tools
	if u.err != nil {
		if q.id == omtID {
			a.omtStyle = omtStyle{}
		}
		b.page, b.request = builtin.Page{}, builtin.Request{}
		a.pluginPage("failed", "Plugin request failed", "", printable(u.err.Error()), "", "Check the outcome before repeating any action.")
		return
	}
	if q.kind != "tool" {
		b.items = u.tools
		b.selected = min(b.selected, max(0, len(b.items)-1))
		b.page, b.request, b.distribution = builtin.Page{}, builtin.Request{}, ""
		a.plugins.mode = "catalog"
		for _, item := range b.items {
			if item.ID == omtID && !item.Enabled {
				a.omtStyle = omtStyle{}
				break
			}
		}
		if b.wantWorkspace {
			b.wantWorkspace = false
			a.beginWorkspace()
			return
		}
		if q.kind == "distribution" && b.returnMode == "bundles" {
			a.plugins.mode = "bundles"
		}
		a.builtinMenu(true)
		if q.kind == "distribution" {
			a.notice = "Catalog updated; review permissions separately"
		}
		return
	}
	if q.id == omtID {
		for i, item := range b.items {
			if item.ID == omtID {
				b.selected = i
				break
			}
		}
		a.syncOMTStyle(u.toolPage)
		switch q.tool.Op {
		case "open":
			b.fromWorkspace = false
			b.page, b.request, b.index = u.toolPage, builtin.Request{}, 0
			a.plugins.mode, a.notice = "workspace", ""
			a.workspaceMenu(true)
			if b.wantAlias {
				b.wantAlias = false
				a.runWorkspaceAlias()
			}
			return
		case "terminal-settings", "set-terminal":
			if len(u.toolPage.Actions) > 0 && strings.HasPrefix(u.toolPage.Actions[0].Key, "terminal:") {
				u.toolPage.Actions = u.toolPage.Actions[1:]
			}
		}
	}
	live := q.tool.Op == "open" && (q.id == "agents" || q.id == "usage")
	keep := live && a.plugins.mode == "tool"
	if live {
		b.refresh = time.After(5 * time.Second)
	}
	if !keep || b.index >= len(u.toolPage.Actions) || b.index >= len(b.page.Actions) || b.page.Actions[b.index] != u.toolPage.Actions[b.index] {
		b.index = 0
	}
	b.page, b.request = u.toolPage, builtin.Request{}
	a.plugins.mode = "tool"
	a.builtinMenu(!keep)
}

func (a *console) builtinMenu(focus bool) {
	b := &a.plugins.tools
	if a.plugins.mode == "workspace" {
		a.workspaceMenu(focus)
		return
	}
	a.input, a.notice = "", ""
	var lines []string
	selected := -1
	add := func(label string, current bool) {
		prefix := "  "
		if current {
			selected, prefix = len(lines), "> "
		}
		lines = append(lines, prefix+printable(label))
	}
	switch a.plugins.mode {
	case "catalog":
		for i, item := range b.items {
			state := "not installed"
			if item.Enabled {
				state = "enabled"
			} else if item.Installed {
				state = "inactive"
			}
			add(align(printable(item.Title), printable(state), a.width-7), i == b.selected)
		}
		if len(b.items) > 0 {
			item := b.items[b.selected]
			lines = append(lines, "", item.Permission, item.Description)
		}
	case "bundles":
		for i, bundle := range builtinBundles {
			add(bundle.label, i == b.bundle)
		}
		lines = append(lines, "", builtinBundles[b.bundle].name, "Presets install inactive and never grant permissions.")
	default:
		for i, choice := range b.page.Actions {
			add(choice.Label, i == b.index)
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, strings.Split(b.page.Text, "\n")...)
	}
	a.lines = lines
	a.rebuild()
	if focus {
		a.scroll = 0
		if selected > 0 {
			n := max(43, a.width-5)
			row := 0
			for _, line := range lines[:selected] {
				row += max(1, (len(line)+n-1)/n)
			}
			a.scroll = min(max(0, row-a.room()/2), a.maxScroll())
		}
	}
}

func (a *console) builtinHints() (title, status, prompt, hints string) {
	b := &a.plugins.tools
	title, hints = "Built-in plugins", "PgUp/PgDn scroll   Esc back"
	switch a.plugins.mode {
	case "workspace":
		return "Agent workspace", "", "Search", "Arrows select  Enter open  Esc back"
	case "bundles":
		return "Built-in plugins / Bundles", "i install   u update   x remove", "", "Arrows select  Esc plugins"
	}
	if len(b.items) == 0 {
		return
	}
	item := b.items[b.selected]
	if a.plugins.mode != "catalog" {
		title += "   /   " + printable(item.Title)
	}
	switch a.plugins.mode {
	case "catalog":
		status = "Enter install"
		if item.Enabled {
			status = "Enter open  d disable  u update  x remove"
		} else if item.Installed {
			status = "Enter enable  u update  x remove"
		}
		hints = "Arrows select  b bundles  r refresh  Esc"
	case "tool":
		status = "r home   d disable"
		if b.page.Checkpoint != nil {
			status += "   c apply to chat"
		} else if b.page.Context != "" {
			status += "   c add to draft"
		}
		if len(b.page.Actions) > 0 {
			hints = "Arrows select   Enter   PgDn scroll   Esc"
		}
	case "tool-input":
		prompt, hints = "Input", "Enter continue   Ctrl-U clear   Esc back"
	case "tool-confirm":
		prompt, hints = "Type "+b.verb, "PgDn review   Enter confirm   Esc back"
	}
	return
}

func (a *console) builtinKey(k key) {
	b := &a.plugins.tools
	mode := a.plugins.mode
	if k.name == "esc" {
		b.refresh = nil
		switch {
		case !a.busy() && (mode == "tool-input" || mode == "tool-confirm"):
			b.request, b.distribution = builtin.Request{}, ""
			a.plugins.mode = b.returnMode
			if a.plugins.mode == "workspace" {
				b.fromWorkspace = false
			}
			a.builtinMenu(true)
		case mode == "bundles":
			a.plugins.mode = "catalog"
			a.builtinMenu(true)
		case mode == "workspace" && b.workspaceFromCatalog:
			b.workspaceFromCatalog = false
			b.workspaceQuery, b.workspaceIndex = "", 0
			a.builtinList()
		case b.fromWorkspace || mode == "tool" && len(b.items) > 0 && b.items[b.selected].ID == omtID:
			b.fromWorkspace, b.wantWorkspace = false, true
			b.wantAlias = false
			a.builtinList()
		case mode == "catalog" || mode == "workspace" || mode == "failed" && len(b.items) == 0:
			fromCards, scroll := b.fromCards, b.scroll
			*b = builtinPanel{}
			if fromCards {
				a.openPlugins()
			} else {
				a.closeLayer()
				if a.screen == "chat" {
					a.scroll = min(scroll, a.maxScroll())
				}
			}
		default:
			a.builtinList()
		}
		return
	}
	if a.busy() {
		return
	}
	switch mode {
	case "workspace":
		a.workspaceKeyInput(k)
		return
	case "bundles":
		a.builtinBundleKey(k)
		return
	}
	if mode == "failed" || len(b.items) == 0 {
		a.move(k.name)
		return
	}
	item := b.items[b.selected]
	switch mode {
	case "tool-confirm":
		if a.typedApproval(k, b.verb) {
			if b.distribution != "" {
				body := encoded(map[string]string{"name": b.distribution, "action": b.verb})
				a.load(query{kind: "distribution", id: b.distribution, command: &action{body: []byte(body)}})
			} else if b.verb == "run" {
				a.load(query{kind: "tool", id: item.ID, tool: b.request})
			} else {
				body := encoded(map[string]any{"permission": item.Permission, "enabled": b.verb == "enable"})
				a.load(query{kind: "permission", id: item.ID, command: &action{body: []byte(body)}})
			}
		}
		return
	case "tool-input":
		if k.name == "enter" {
			b.request.Input, a.input = a.input, ""
			a.reviewBuiltin()
		} else if k.name == "pgdn" || k.name == "pgup" {
			a.move(k.name)
		} else {
			a.edit(k)
			if len(a.input) > 16<<10 || k.name == "oversize" {
				a.input, a.notice = "", "Input too large (16 KiB max)"
			}
		}
		return
	}
	switch k.name {
	case "b":
		if mode == "catalog" {
			a.plugins.mode = "bundles"
			a.builtinMenu(true)
		}
	case "u", "x":
		if mode == "catalog" && item.Installed {
			verb := "update"
			if k.name == "x" {
				verb = "remove"
			}
			a.reviewDistribution(item.ID, item.Title, verb)
		}
	case "up", "down", "k", "j", "backtab", "\t":
		dir := "down"
		if k.name == "up" || k.name == "k" || k.name == "backtab" {
			dir = "up"
		}
		if mode == "catalog" {
			b.selected = cycle(b.selected, len(b.items), dir)
		} else if len(b.page.Actions) > 0 {
			b.index = cycle(b.index, len(b.page.Actions), dir)
		} else {
			a.move(dir)
			return
		}
		a.builtinMenu(true)
	case "r":
		if mode == "catalog" {
			a.builtinList()
		} else {
			a.runBuiltinHome()
		}
	case "c":
		if mode == "tool" && b.page.Checkpoint != nil {
			a.applyBuiltinCheckpoint()
			return
		}
		if mode == "tool" && b.page.Context != "" {
			text := "Context:\n" + b.page.Context
			c := &a.chat
			if c.draft != "" {
				text = "\n\n" + text
			}
			if len(c.draft)+len(text) > plan.MaxModelPromptBytes {
				a.notice = "Context would exceed 16 KiB"
				return
			}
			c.replaceDraft(len(c.draft), len(c.draft), text)
			*b = builtinPanel{}
			a.openChat()
		}
	case "enter", "d":
		if k.name == "d" && !item.Enabled {
			return
		}
		if k.name == "enter" && mode == "tool" && len(b.page.Actions) == 0 {
			return
		}
		b.refresh = nil
		if !item.Enabled && !item.Installed {
			a.reviewDistribution(item.ID, item.Title, "install")
		} else if k.name == "d" || !item.Enabled {
			a.reviewBuiltinPermission(item)
		} else if mode == "catalog" {
			if item.ID == omtID && !b.fromWorkspace {
				b.workspaceFromCatalog = true
				b.workspaceQuery, b.workspaceIndex = "", 0
				b.wantAlias = false
			}
			a.runBuiltinHome()
		} else {
			choice := b.page.Actions[b.index]
			if item.ID == omtID && a.workspaceChoice(choice) {
				return
			}
			b.verb, b.returnMode, b.distribution = "run", mode, ""
			b.request = builtin.Request{Op: choice.Op, Key: choice.Key}
			if choice.Prompt != "" {
				a.pluginPage("tool-input", choice.Label, "", choice.Prompt)
			} else {
				a.reviewBuiltin()
			}
		}
	default:
		a.move(k.name)
	}
}

func (a *console) builtinBundleKey(k key) {
	b := &a.plugins.tools
	switch k.name {
	case "up", "k", "backtab":
		b.bundle = cycle(b.bundle, len(builtinBundles), "up")
		a.builtinMenu(true)
	case "down", "j", "\t":
		b.bundle = cycle(b.bundle, len(builtinBundles), "down")
		a.builtinMenu(true)
	case "enter", "i", "u", "x":
		verb := "install"
		if k.name == "u" {
			verb = "update"
		} else if k.name == "x" {
			verb = "remove"
		}
		bundle := builtinBundles[b.bundle]
		a.reviewDistribution(bundle.name, bundle.label, verb)
	default:
		a.move(k.name)
	}
}

func (a *console) reviewDistribution(name, label, verb string) {
	b := &a.plugins.tools
	b.distribution, b.verb, b.returnMode = name, verb, a.plugins.mode
	note := "New plugins are installed inactive. Review permissions separately."
	switch verb {
	case "update":
		note = "Reconcile with this executable. This does not download code or grant access."
	case "remove":
		note = "Remove the selected distribution and revoke its plugin access. This does not undo past effects."
		if strings.HasPrefix(name, "oh-my-tuktuk") {
			note += " Bundle removal includes members shared with other presets or installed individually."
		}
	}
	a.pluginPage("tool-confirm", verb+" "+label+"?", name, "", note)
}

func (a *console) reviewBuiltinPermission(item builtin.Info) {
	b := &a.plugins.tools
	b.distribution, b.returnMode, b.verb = "", a.plugins.mode, "enable"
	if item.Enabled {
		b.verb = "disable"
	}
	a.pluginPage("tool-confirm", b.verb+" "+item.Title+" for this TukTuk home?", "Permission: "+item.Permission, "", item.Description)
}

func (a *console) reviewBuiltin() {
	b := &a.plugins.tools
	choice := b.page.Actions[b.index]
	if choice.Confirm == "" {
		a.load(query{kind: "tool", id: b.items[b.selected].ID, tool: b.request})
		return
	}
	lines := []string{choice.Label, ""}
	if choice.Prompt == "" {
		lines = append(lines, strings.Split(b.page.Text, "\n")...)
	}
	lines = append(lines, "", choice.Confirm)
	if choice.Prompt != "" {
		lines = append(lines, "", "Input: "+quote(b.request.Input))
	}
	a.pluginPage("tool-confirm", lines...)
}
