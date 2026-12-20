package extensions

import (
	"errors"
	"strings"
	"testing"
)

func TestLifecycleRejectsOnlineTransformGrants(t *testing.T) {
	m := grantedTransform(t)
	p, err := m.Preview("notes")
	if err != nil || p.State != "enabled" || p.Text == transformed {
		t.Fatal("expected raw transform preview", err)
	}
	if m.Disable("notes", p.Revision) == nil || m.Remove("notes", p.Revision) == nil ||
		m.Update("notes", p.Revision, syntheticPackage(t, 2, transformMeta, transformPanel)) == nil {
		t.Fatal("changed a granted transform online")
	}
	expectText(t, m, transformed)
	if err := RevokeTransform(m.root, "notes"); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	p, err = m.Preview("notes")
	if err != nil || p.State != "disabled" || m.EnableRevision("notes", p.Revision) == nil ||
		m.Update("notes", p.Revision, syntheticPackage(t, 1, meta, panel)) == nil {
		t.Fatal("revoked transform enabled or downgraded online", err)
	}
	expectInactive(t, m)
}

func TestLifecycleRequiresExactInactivePackage(t *testing.T) {
	m := enabled(t)
	p, err := m.Preview("notes")
	if err != nil {
		t.Fatal(err)
	}
	newData := syntheticPackage(t, 1, meta, strings.Replace(panel, "original", "edited", 1))
	if err := m.Update("notes", p.Revision, newData); !errors.Is(err, ErrChanged) {
		t.Fatal("replaced an enabled package", err)
	}
	if err := m.Disable("notes", p.Revision); err != nil {
		t.Fatal(err)
	}
	expectInactive(t, m)
	p, err = m.Preview("notes")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Update("notes", p.Revision, newData); err != nil {
		t.Fatal(err)
	}
	if err := m.EnableRevision("notes", p.Revision); !errors.Is(err, ErrChanged) {
		t.Fatal("old preview authorized new text", err)
	}
	p, err = m.Preview("notes")
	if err != nil || p.Text != "edited" || p.State != "disabled" {
		t.Fatal("update did not stay disabled", err)
	}
	put(t, m, "plugins/notes/unrelated", "mine")
	if m.Remove("notes", p.Revision) == nil || m.Update("notes", p.Revision, newData) == nil {
		t.Fatal("unexpected files must prevent replacement or removal")
	}
	if data, err := m.root.ReadFile("plugins/notes/unrelated"); err != nil || string(data) != "mine" {
		t.Fatal("lost unrelated file", err)
	}
}
