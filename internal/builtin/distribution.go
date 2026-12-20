package builtin

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"strings"

	"tuktuk/internal/home"
)

// Unprefixed plugins shipped before installation state existed. An absent
// entry preserves their original availability. An empty value means installed
// without authority, while removal always revokes the pinned permission.
const removed = "!removed"

func installed(grants map[string]string, id string) bool {
	value, ok := grants[id]
	if !ok {
		return !strings.HasPrefix(id, "omt-")
	}
	return value != removed
}

var bundles = map[string][]string{
	"minimal":   {"omt-workspace", "omt-sessions", "omt-context", "omt-models", "usage"},
	"developer": {"omt-workspace", "omt-planner", "files", "git", "omt-terminal", "omt-lsp", "omt-debug", "omt-eval", "omt-forge"},
	"agents":    {"omt-workspace", "agents", "omt-planner", "omt-advisor", "omt-vibe", "omt-models", "memory", "omt-skills", "omt-rules", "mcp"},
	"research":  {"omt-workspace", "omt-research", "omt-browser", "omt-search", "omt-eval", "omt-context", "omt-media"},
}

func distributionIDs(name string) []string {
	if name == "oh-my-tuktuk" || name == "oh-my-tuktuk/full" {
		ids := make([]string, len(catalog))
		for i, p := range catalog {
			ids[i] = p.ID
		}
		return ids
	}
	if key, ok := strings.CutPrefix(name, "oh-my-tuktuk/"); ok {
		return bundles[key]
	}
	if _, ok := find(name); ok {
		return []string{name}
	}
	if id, ok := strings.CutPrefix(name, "omt-"); ok && !strings.HasPrefix(id, "omt-") {
		if _, ok := find(id); ok {
			return []string{id}
		}
	}
	return nil
}

func (m *Manager) save(grants map[string]string) error {
	data, err := json.Marshal(grants)
	if err != nil {
		return err
	}
	if err := home.Atomic(m.host.Root, grantsFile, data); err != nil {
		return err
	}
	m.grants = grants
	return nil
}

// Distribute reconciles a selection against the running executable. Updating
// never downloads code or widens an existing grant. Bundles are selections,
// not ownership records: removing one removes all its listed members.
func (m *Manager) Distribute(name, action string) error {
	ids := distributionIDs(name)
	if len(ids) == 0 || (action != "install" && action != "update" && action != "remove") {
		return ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.grants == nil {
		return ErrDisabled
	}
	grants := maps.Clone(m.grants)
	for _, id := range ids {
		p, ok := find(id)
		if !ok {
			return ErrInvalid
		}
		if action == "remove" {
			grants[id] = removed
		} else if grants[id] != p.Permission {
			grants[id] = ""
		}
	}
	old := m.grants
	if maps.Equal(old, grants) {
		return nil
	}
	if err := m.save(grants); err != nil {
		return err
	}
	if action == "remove" {
		for _, id := range ids {
			p, _ := find(id)
			if p.SetEnabled != nil && old[id] == p.Permission {
				p.SetEnabled(m.host, false)
			}
		}
	}
	return nil
}

var marketplacePlugin = Plugin{
	ID: "omt-marketplace", Title: "Marketplace", Permission: "catalog:read",
	Description: "Search modules and inspect bundle membership and permissions in this build. Install from the plugin catalog.",
	Open:        marketplacePage,
}

func marketplacePage(_ context.Context, _ Host, r Request) (Page, error) {
	var text strings.Builder
	page := Page{}
	switch r.Op {
	case "open":
		if r.Input != "" || r.Key != "" {
			return Page{}, ErrInvalid
		}
		text.WriteString("Local distribution · oh-my-tuktuk\nInstall from Plugins. Review permissions separately. Update the executable to receive new code.")
		page.Actions = append(page.Actions, Action{Label: "Search modules", Op: "search", Prompt: "Name or description"})
		for _, key := range []string{"minimal", "developer", "agents", "research", "full"} {
			page.Actions = append(page.Actions, Action{Label: key, Op: "bundle", Key: key})
		}
	case "bundle":
		ids := distributionIDs("oh-my-tuktuk/" + r.Key)
		if r.Input != "" || len(ids) == 0 {
			return Page{}, ErrInvalid
		}
		fmt.Fprintf(&text, "oh-my-tuktuk/%s\nRemoval includes shared members.\n", r.Key)
		for _, id := range ids {
			p, _ := find(id)
			fmt.Fprintf(&text, "\n%s · %s\n%s\n", id, p.Permission, p.Description)
		}
	case "search":
		if r.Key != "" {
			return Page{}, ErrInvalid
		}
		q := strings.ToLower(strings.TrimSpace(r.Input))
		for _, p := range catalog {
			if strings.Contains(strings.ToLower(p.ID+" "+p.Title+" "+p.Description), q) {
				fmt.Fprintf(&text, "%s · %s · %s\n%s\n\n", p.Title, p.ID, p.Permission, p.Description)
			}
		}
		if text.Len() == 0 {
			text.WriteString("No matching modules.")
		}
	default:
		return Page{}, ErrInvalid
	}
	page.Text = text.String()
	return page, nil
}
