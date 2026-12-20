package builtin

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"sync"

	"tuktuk/internal/home"
)

var workspacePlugin = Plugin{
	ID:          "omt-workspace",
	Title:       "oh-my-tuktuk",
	Permission:  "workspace.navigate",
	Description: "Open the agent workspace, discover commands and inspect recent runs. Other plugins and actions keep their own permissions.",
	Open:        openOMTWorkspace,
}

const omtWorkspaceConfig = "omt-workspace.json"

var omtWorkspaceMu sync.Mutex

type omtTerminalPrefs struct {
	Version int    `json:"version"`
	Theme   string `json:"theme"`
	Layout  string `json:"layout"`
	Key     string `json:"shortcut"`
}

func (p *omtTerminalPrefs) set(kind, value string) bool {
	switch kind {
	case "theme":
		if value == "default" || value == "amber" || value == "plain" {
			p.Theme = value
			return true
		}
	case "layout":
		if value == "detailed" || value == "compact" {
			p.Layout = value
			return true
		}
	case "shortcut":
		if value == "off" || value == "f2" || value == "f4" {
			p.Key = value
			return true
		}
	}
	return false
}

func omtTerminalSettings(host Host, req Request) (omtTerminalPrefs, error) {
	omtWorkspaceMu.Lock()
	defer omtWorkspaceMu.Unlock()
	prefs := omtTerminalPrefs{Version: 1, Theme: "default", Layout: "detailed", Key: "off"}
	data, err := home.ReadPrivateConfig(host.Root, omtWorkspaceConfig)
	if err == nil {
		var saved omtTerminalPrefs
		if json.Unmarshal(data, &saved) != nil || saved.Version != 1 || !prefs.set("theme", saved.Theme) || !prefs.set("layout", saved.Layout) || !prefs.set("shortcut", saved.Key) {
			return prefs, errors.New("invalid private omt-workspace.json preferences")
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return prefs, err
	}
	if req.Op == "set-terminal" {
		kind, value, ok := strings.Cut(req.Key, ":")
		if !ok || req.Input != "" || !prefs.set(kind, value) {
			return prefs, ErrInvalid
		}
		data, err := json.Marshal(prefs)
		if err != nil {
			return prefs, err
		}
		if err := home.Atomic(host.Root, omtWorkspaceConfig, data); err != nil {
			return prefs, err
		}
	}
	return prefs, nil
}

func workspaceNav(label, key string) Action {
	return Action{Label: label, Op: "workspace-nav", Key: key}
}

func openOMTWorkspace(ctx context.Context, host Host, req Request) (Page, error) {
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	if req.Op != "set-terminal" && (req.Key != "" || req.Input != "") {
		return Page{}, ErrInvalid
	}
	switch req.Op {
	case "open", "terminal-settings", "set-terminal":
		prefs, err := omtTerminalSettings(host, req)
		if err != nil {
			return Page{}, err
		}
		settings := workspaceNav("Terminal theme, layout and shortcut", "terminal:"+prefs.Theme+":"+prefs.Layout+":"+prefs.Key)
		if req.Op == "open" {
			return Page{
				Text: "Agent workspace\nSearch commands to open a tool, inspect a run or adjust appearance. Try /omt runs or /omt permissions. Ordinary chat stays tool-free, and each plugin keeps its own permission.\nTerminal preferences live in private omt-workspace.json. Use Appearance and Shortcuts for browser preferences.",
				Actions: []Action{
					{Label: "Recent runs", Op: "runs"},
					workspaceNav("Task activity", "activity"),
					workspaceNav("Review permissions and manage plugins", "permissions"),
					workspaceNav("Appearance: theme and layout", "appearance"),
					workspaceNav("Keyboard shortcuts", "shortcuts"),
					settings,
				},
			}, nil
		}
		p := Page{Text: fmt.Sprintf("Terminal preferences\nTheme: %s  Layout: %s  Shortcut: %s\nSaved privately in omt-workspace.json. Open /omt once each terminal session to load your function-key shortcut. NO_COLOR overrides the theme.", prefs.Theme, prefs.Layout, prefs.Key), Actions: []Action{settings}}
		for _, entry := range [...]struct{ label, key string }{
			{"Theme: Terminal default", "theme:default"}, {"Theme: Amber", "theme:amber"}, {"Theme: Plain", "theme:plain"},
			{"Layout: Detailed", "layout:detailed"}, {"Layout: Compact", "layout:compact"},
			{"Shortcut: Off", "shortcut:off"}, {"Shortcut: F2", "shortcut:f2"}, {"Shortcut: F4", "shortcut:f4"},
		} {
			p.Actions = append(p.Actions, Action{Label: entry.label, Op: "set-terminal", Key: entry.key, Confirm: "Save " + entry.label + " for this TukTuk home?"})
		}
		return p, nil
	case "runs":
		const limit = 12
		runs := host.Engine.List()
		p := Page{Text: "Recent runs (read-only). Select a run to inspect it in Workflows.", Actions: []Action{{Label: "Workspace home", Op: "open"}}}
		if len(runs) == 0 {
			p.Text = "No runs have been recorded in this TukTuk home."
		}
		for _, run := range runs[:min(limit, len(runs))] {
			label := fmt.Sprintf("%s / %s / %.8s", run.PlanID, run.Status, run.ID)
			p.Actions = append(p.Actions, workspaceNav(label, "run:"+run.ID))
		}
		if len(runs) > limit {
			p.Text += " The latest 12 are shown. Open Workflows to see all runs."
		}
		p.Actions = append(p.Actions, workspaceNav("All runs in Workflows", "all-runs"))
		return p, nil
	default:
		return Page{}, ErrInvalid
	}
}
