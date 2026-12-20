package tui

import (
	"strings"

	"tuktuk/internal/builtin"
	"tuktuk/internal/plan"
)

const omtID = "omt-workspace"

var builtinBundles = [...]struct{ label, name string }{
	{"oh-my-tuktuk (default)", "oh-my-tuktuk"},
	{"Minimal", "oh-my-tuktuk/minimal"},
	{"Developer", "oh-my-tuktuk/developer"},
	{"Agents", "oh-my-tuktuk/agents"},
	{"Research", "oh-my-tuktuk/research"},
	{"Full", "oh-my-tuktuk/full"},
}

type omtCommand struct {
	action builtin.Action
	alias  string
	state  string
}

type omtStyle struct{ theme, layout, key string }

func (a *console) openOMT(queryText string) {
	scroll := a.scroll
	a.overlay("plugins")
	a.plugins.tools = builtinPanel{active: true, wantWorkspace: true, workspaceQuery: queryText, wantAlias: queryText != "", scroll: scroll}
	a.builtinList()
}

func (a *console) beginWorkspace() {
	b := &a.plugins.tools
	for i, item := range b.items {
		if item.ID != omtID {
			continue
		}
		b.selected = i
		if item.Enabled {
			a.runBuiltinHome()
			return
		}
		a.builtinMenu(true)
		if item.Installed {
			a.notice = "Enable oh-my-tuktuk to open /omt"
		} else {
			a.notice = "Install oh-my-tuktuk to open /omt"
		}
		return
	}
	a.notice = "oh-my-tuktuk is not available on this server"
}

func (a *console) syncOMTStyle(page builtin.Page) {
	for _, action := range page.Actions {
		if action.Op != "workspace-nav" || !strings.HasPrefix(action.Key, "terminal:") {
			continue
		}
		parts := strings.Split(action.Key, ":")
		if len(parts) == 4 {
			a.omtStyle = omtStyle{parts[1], parts[2], parts[3]}
		}
		return
	}
}

func (a *console) workspaceMenu(center bool) {
	b := &a.plugins.tools
	query := strings.ToLower(strings.TrimSpace(b.workspaceQuery))
	b.commands = b.commands[:0]
	appendChoice := func(choice builtin.Action, alias, state string) {
		if query == "" || strings.Contains(strings.ToLower(choice.Label+" "+alias+" "+choice.Key+" "+state), query) {
			b.commands = append(b.commands, omtCommand{choice, alias, state})
		}
	}
	for _, choice := range b.page.Actions {
		// Root palette entries only navigate. Input and mutation reviews stay in tool pages.
		if choice.Prompt != "" || choice.Confirm != "" || (choice.Op != "workspace-nav" && choice.Op != "runs") {
			continue
		}
		alias := choice.Key
		switch {
		case choice.Op == "runs":
			alias = "runs"
		case strings.HasPrefix(choice.Key, "terminal:"):
			alias = "appearance theme themes layout shortcuts"
		case choice.Key == "appearance" || choice.Key == "shortcuts":
			continue // one native terminal settings surface
		case choice.Key == "permissions":
			alias = "permissions plugins marketplace"
		}
		appendChoice(choice, alias, "")
	}
	for _, item := range b.items {
		if item.ID == omtID {
			continue
		}
		alias := strings.TrimPrefix(item.ID, "omt-")
		switch alias {
		case "git":
			alias += " changes"
		case "files":
			alias += " explorer"
		case "planner":
			alias += " plan"
		}
		state := "Ready"
		if !item.Enabled {
			state = "Needs permission"
			if !item.Installed {
				state = "Not installed"
			}
		}
		appendChoice(builtin.Action{Label: item.Title, Op: "workspace-nav", Key: "plugin:" + item.ID}, alias, state)
	}
	b.workspaceIndex = min(b.workspaceIndex, max(0, len(b.commands)-1))
	lines := make([]string, 0, len(b.commands)+4)
	first := 0
	n := max(41, a.width-7)
	if a.omtStyle.layout != "compact" && len(b.commands) > 0 {
		lines = append(lines, "  "+align("Command", "Access", n))
		first = 1
	}
	for i, command := range b.commands {
		prefix := "  "
		if i == b.workspaceIndex {
			prefix = "> "
		}
		lines = append(lines, prefix+align(printable(command.action.Label), command.state, n))
	}
	if len(lines) == 0 {
		lines = append(lines, "No matching commands. Clear the search to see all commands.")
	}
	if a.omtStyle.layout != "compact" {
		lines = append(lines, "")
		lines = append(lines, strings.Split(b.page.Text, "\n")...)
	}
	a.input, a.lines = b.workspaceQuery, lines
	a.rebuild()
	if center {
		a.scroll = min(max(0, first+b.workspaceIndex-a.room()/2), a.maxScroll())
	}
}

func (a *console) workspaceChoice(choice builtin.Action) bool {
	if choice.Op != "workspace-nav" || choice.Confirm != "" || choice.Prompt != "" {
		return false
	}
	b := &a.plugins.tools
	key := choice.Key
	switch {
	case strings.HasPrefix(key, "terminal:"):
		a.load(query{kind: "tool", id: omtID, tool: builtin.Request{Op: "terminal-settings"}})
	case strings.HasPrefix(key, "plugin:"):
		id := strings.TrimPrefix(key, "plugin:")
		for i, item := range b.items {
			if item.ID != id {
				continue
			}
			b.selected, b.fromWorkspace = i, true
			if item.Enabled {
				a.runBuiltinHome()
			} else if item.Installed {
				a.reviewBuiltinPermission(item)
			} else {
				a.reviewDistribution(item.ID, item.Title, "install")
			}
			break
		}
	case key == "permissions":
		b.fromWorkspace = true
		a.builtinList()
	case key == "activity", key == "all-runs", strings.HasPrefix(key, "run:"):
		id := strings.TrimPrefix(key, "run:")
		if key != "activity" && key != "all-runs" && !plan.ValidID(id) {
			return false
		}
		*b = builtinPanel{}
		a.overlay("")
		if key == "activity" {
			a.openChat()
			a.openWorkspace("activity")
		} else if key == "all-runs" {
			a.load(query{kind: "runs"})
		} else {
			a.inspectRun(id, "")
		}
	default:
		return false
	}
	return true
}

func (a *console) workspaceKeyInput(k key) {
	b := &a.plugins.tools
	switch k.name {
	case "enter":
		if len(b.commands) == 0 {
			return
		}
		choice := b.commands[b.workspaceIndex].action
		if !a.workspaceChoice(choice) {
			a.load(queryTool(omtID, choice))
		}
	case "up", "down", "\t", "backtab":
		if len(b.commands) > 0 {
			direction := "down"
			if k.name == "up" || k.name == "backtab" {
				direction = "up"
			}
			b.workspaceIndex = cycle(b.workspaceIndex, len(b.commands), direction)
			a.workspaceMenu(true)
		}
	case "pgup", "pgdn":
		a.move(k.name)
	default:
		if len(a.input)+len(k.text) > 256 || k.name == "oversize" {
			a.notice = "Search must be 256 bytes or fewer"
			return
		}
		a.edit(k)
		if b.workspaceQuery != a.input {
			b.workspaceQuery, b.workspaceIndex = a.input, 0
			a.workspaceMenu(true)
		}
	}
}

func (a *console) runWorkspaceAlias() {
	b := &a.plugins.tools
	query := strings.ToLower(strings.TrimSpace(b.workspaceQuery))
	if query == "" {
		return
	}
	for _, command := range b.commands {
		for alias := range strings.FieldsSeq(command.alias) {
			if query == alias {
				b.workspaceQuery = ""
				b.workspaceIndex = 0
				a.workspaceMenu(true)
				if !a.workspaceChoice(command.action) {
					a.load(queryTool(omtID, command.action))
				}
				return
			}
		}
	}
}

func queryTool(id string, action builtin.Action) query {
	return query{kind: "tool", id: id, tool: builtin.Request{Op: action.Op, Key: action.Key}}
}
