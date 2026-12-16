package model

import (
	"context"
	"os"
	"slices"

	"tuktuk/internal/deployment"
	"tuktuk/internal/workspace"
)

// Workspace reloads and checks a local model's workspace authority before use.
func Workspace(ctx context.Context, root *os.Root, account, name, binding string, tools []string) (workspace.Grant, error) {
	if !ValidBinding(binding) {
		return workspace.Grant{}, ErrBinding
	}
	c, err := load(root)
	if err != nil {
		return workspace.Grant{}, err
	}
	g, err := c.allowed(account)
	if err != nil {
		return workspace.Grant{}, err
	}
	if !g.allows(name) {
		return workspace.Grant{}, ErrNotAllowed
	}
	p := c.policy()
	w, err := p.workspaceGrant(g, name, tools)
	if err != nil {
		return workspace.Grant{}, err
	}
	w = p.permittedWorkspace(w)
	if len(w.Tools) == 0 {
		return workspace.Grant{}, ErrDisabled
	}
	if _, _, err := providers.resolveBound(ctx, root, p, account, g, name, binding); err != nil {
		return workspace.Grant{}, err
	}
	return w, nil
}

func (p accountPolicy) workspaceGrant(g grant, name string, tools []string) (workspace.Grant, error) {
	w, ok := g.Workspaces[name]
	if g.Mode != "local" || !ok || !w.Allows(tools) {
		return workspace.Grant{}, ErrNotAllowed
	}
	if p.deployment != deployment.Connected && slices.Contains(tools, "run_check") {
		return workspace.Grant{}, ErrDisabled
	}
	return w, nil
}

func (p accountPolicy) visibleWorkspaces(g grant, models []string) map[string]workspace.Grant {
	var visible map[string]workspace.Grant
	for _, name := range models {
		w, ok := g.Workspaces[name]
		if !ok {
			continue
		}
		w = p.permittedWorkspace(w)
		if len(w.Tools) == 0 {
			continue
		}
		if visible == nil {
			visible = make(map[string]workspace.Grant)
		}
		visible[name] = w
	}
	return visible
}

func (p accountPolicy) permittedWorkspace(w workspace.Grant) workspace.Grant {
	if p.deployment != deployment.Connected {
		if i, ok := slices.BinarySearch(w.Tools, "run_check"); ok {
			w.Tools = slices.Concat(w.Tools[:i], w.Tools[i+1:])
		}
		w.Check = nil
	}
	return w
}
