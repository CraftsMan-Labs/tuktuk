package model

import (
	"cmp"
	"os"
	"slices"

	"tuktuk/internal/workspace"
)

const explorerTool = "read_file"

// ExplorerWorkspace identifies an owner-configured workspace without exposing
// account credentials or using a provider binding.
type ExplorerWorkspace struct {
	Account string
	Model   string
	ID      string
}

// ExplorerWorkspaces lists local workspace grants that allow reading, in
// account and model order. It does not resolve or contact providers.
func ExplorerWorkspaces(root *os.Root) ([]ExplorerWorkspace, error) {
	c, err := load(root)
	if err != nil {
		return nil, err
	}
	p := c.policy()
	var entries []ExplorerWorkspace
	for account, g := range c.Accounts {
		if p.checkGrant(g) != nil {
			continue
		}
		for name := range g.Workspaces {
			if w, err := p.workspaceGrant(g, name, []string{explorerTool}); err == nil {
				entries = append(entries, ExplorerWorkspace{Account: account, Model: name, ID: w.ID})
			}
		}
	}
	slices.SortFunc(entries, func(a, b ExplorerWorkspace) int {
		return cmp.Or(cmp.Compare(a.Account, b.Account), cmp.Compare(a.Model, b.Model))
	})
	return entries, nil
}

// ExplorerGrant reloads the exact, still-approved workspace for an explorer
// request. The returned grant authorizes read_file only.
func ExplorerGrant(root *os.Root, entry ExplorerWorkspace) (workspace.Grant, error) {
	return ExplorerToolGrant(root, entry, explorerTool)
}

// ExplorerToolGrant narrows an existing readable workspace grant to a single
// Explorer operation. It does not authorize applying a pending edit.
func ExplorerToolGrant(root *os.Root, entry ExplorerWorkspace, tool string) (workspace.Grant, error) {
	switch tool {
	case explorerTool, "search", "edit_file":
	default:
		return workspace.Grant{}, ErrNotAllowed
	}
	c, err := load(root)
	if err != nil {
		return workspace.Grant{}, err
	}
	g, err := c.allowed(entry.Account)
	if err != nil {
		return workspace.Grant{}, err
	}
	tools := []string{explorerTool}
	if tool != explorerTool {
		tools = append(tools, tool)
	}
	w, err := c.policy().workspaceGrant(g, entry.Model, tools)
	if err != nil {
		return workspace.Grant{}, err
	}
	if w.ID != entry.ID {
		return workspace.Grant{}, ErrNotAllowed
	}
	return workspace.Grant{ID: w.ID, Files: w.Files, Tools: []string{tool}}, nil
}
