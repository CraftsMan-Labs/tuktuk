package builtin

import (
	"errors"
	"strings"
	"testing"

	"tuktuk/internal/home"
)

func TestDistributionLifecycle(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	start := func() *Manager {
		m, err := NewManager(Host{Root: root})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := start()
	if err := m.Set(marketplacePlugin.ID, marketplacePlugin.Permission, true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("enabled before install: %v", err)
	}
	if err := m.Distribute("oh-my-tuktuk", "install"); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, item := range m.List() {
		if !item.Installed || item.Enabled || seen[item.ID] || item.Permission == "" || item.Open == nil {
			t.Fatalf("invalid install: %+v", item)
		}
		seen[item.ID] = true
	}
	if err := m.Set(marketplacePlugin.ID, marketplacePlugin.Permission, true); err != nil {
		t.Fatal(err)
	}
	if err := m.Distribute("oh-my-tuktuk/full", "update"); err != nil {
		t.Fatal(err)
	}
	m.Close()
	m = start()
	defer m.Close()
	for _, key := range []string{"minimal", "developer", "agents", "research", "full"} {
		p, err := m.Run(t.Context(), marketplacePlugin.ID, Request{Op: "bundle", Key: key})
		if err != nil || !strings.Contains(p.Text, "omt-workspace") {
			t.Fatalf("bundle %s: %v %s", key, err, p.Text)
		}
	}
	if err := m.Distribute("omt-marketplace", "remove"); err != nil {
		t.Fatal(err)
	}
	if err := m.Distribute("omt-marketplace", "install"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Run(t.Context(), marketplacePlugin.ID, Request{Op: "open"}); !errors.Is(err, ErrDisabled) {
		t.Fatalf("reinstall restored authority: %v", err)
	}
	if err := m.Distribute("omt-memory", "remove"); err != nil {
		t.Fatal(err)
	}
	if err := m.Set(memoryPlugin.ID, memoryPlugin.Permission, true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("legacy removal bypass: %v", err)
	}
}

func TestBenchmarkFixtureAlignment(t *testing.T) {
	for _, raw := range []string{`["first"]`, `["first",null]`, `["a","b","c"]`} {
		if _, err := benchmarkResults(raw, false, 2); err == nil {
			t.Fatalf("accepted invalid trial %s", raw)
		}
	}
	const pair = `["second","first"]`
	if _, err := benchmarkResults(pair, true, 2); err == nil {
		t.Fatal("accepted truncated trial")
	}
	values, err := benchmarkResults(pair, false, 2)
	if err != nil || values[0] != "second" || values[1] != "first" {
		t.Fatalf("lost result order: %v %v", values, err)
	}
}
