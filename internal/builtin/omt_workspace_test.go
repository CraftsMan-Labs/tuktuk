package builtin

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/policy"
)

func TestOMTWorkspaceDoesNotGrantOtherPlugins(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	m, err := NewManager(Host{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	open := Request{Op: "open"}
	if err := m.Distribute(workspacePlugin.ID, "install"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Run(t.Context(), workspacePlugin.ID, open); !errors.Is(err, ErrDisabled) {
		t.Fatalf("install granted workspace access: %v", err)
	}
	if err := m.Set(workspacePlugin.ID, workspacePlugin.Permission, true); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Run(t.Context(), workspacePlugin.ID, open); err != nil {
		t.Fatal(err)
	}
	for _, item := range m.List() {
		if item.ID != workspacePlugin.ID && item.Enabled {
			t.Fatalf("workspace implicitly granted %s", item.ID)
		}
	}
	if _, err := root.Stat(omtWorkspaceConfig); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("opening workspace created preferences: %v", err)
	}
	if err := m.Set(workspacePlugin.ID, workspacePlugin.Permission, false); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Run(t.Context(), workspacePlugin.ID, Request{Op: "set-terminal", Key: "theme:amber"}); !errors.Is(err, ErrDisabled) {
		t.Fatalf("revoked workspace could still mutate preferences: %v", err)
	}
}

func TestOMTWorkspacePreservesAndLimitsPreferences(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	host := Host{Root: root}
	for _, key := range []string{"theme:amber", "layout:compact", "shortcut:f4"} {
		if _, err := openOMTWorkspace(t.Context(), host, Request{Op: "set-terminal", Key: key}); err != nil {
			t.Fatalf("save %s: %v", key, err)
		}
	}
	for _, req := range []Request{
		{Op: "set-terminal", Key: "theme:../config"},
		{Op: "set-terminal", Key: "shortcut:f2", Input: strings.Repeat("x", 4096)},
		{Op: "workspace-nav", Key: "run:other"},
	} {
		if _, err := openOMTWorkspace(t.Context(), host, req); !errors.Is(err, ErrInvalid) {
			t.Fatalf("unsafe request %q accepted: %v", req.Op, err)
		}
	}
	page, err := openOMTWorkspace(t.Context(), host, Request{Op: "open"})
	if err != nil || !slices.ContainsFunc(page.Actions, func(action Action) bool { return action.Key == "terminal:amber:compact:f4" }) {
		t.Fatalf("saved preferences were not restored: %+v, %v", page.Actions, err)
	}
	if err := root.Chmod(omtWorkspaceConfig, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := openOMTWorkspace(t.Context(), host, Request{Op: "terminal-settings"}); err == nil {
		t.Fatal("read non-private workspace settings")
	}
}

func TestOMTWorkspaceRecentRunsAreBoundedAndNavigable(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "")
	root, err := home.Open(t.TempDir() + "/home")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	e, err := engine.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { e.Stop(); e.Wait() }()
	if err := home.Atomic(root, "workflows/example.json", []byte(`{"version":1,"id":"example","start":"end","steps":[{"id":"end","type":"end"}]}`)); err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]bool)
	for i := range 15 {
		v, err := e.Start(policy.Operator, engine.Start{PlanID: "example", Input: []byte(`{}`), CommandID: fmt.Sprintf("demo-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		ids[v.ID] = true
	}
	page, err := openOMTWorkspace(t.Context(), Host{Root: root, Engine: e}, Request{Op: "runs"})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	for _, action := range page.Actions {
		if id, ok := strings.CutPrefix(action.Key, "run:"); ok {
			if !ids[id] || action.Op != "workspace-nav" || action.Prompt != "" || action.Confirm != "" {
				t.Fatalf("unexpected run navigation: %+v", action)
			}
			delete(ids, id)
			n++
		}
	}
	if n != 12 || !slices.ContainsFunc(page.Actions, func(action Action) bool { return action.Key == "all-runs" }) {
		t.Fatalf("run overview missing its navigable cap: %+v", page.Actions)
	}
}
