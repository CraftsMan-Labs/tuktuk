package main

import (
	"errors"
	"io/fs"
	"testing"

	"tuktuk/internal/extensions"
	"tuktuk/internal/home"
)

func TestTransformCommandProfileAndDurableRevocation(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := home.Dir(root, "imports/notes"); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		"imports/notes/manifest.json": `{"version":2,"id":"notes","permissions":["ui:inspector","ui:inspector-transform"]}`,
		"imports/notes/ui.json":       `{"slot":"app.inspector","title":"Notes","text":"  body  ","transform":[{"op":"trim"}]}`,
	} {
		if err := home.Atomic(root, path, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	grant := []string{"grant-transform", "notes"}
	revoke := []string{"revoke-transform", "notes"}
	for _, profile := range []string{"restricted", "air-gapped", "misspelled"} {
		t.Setenv("TUKTUK_PROFILE", profile)
		if err := transformCommand(root, grant); err == nil {
			t.Fatalf("profile %q granted execution", profile)
		}
		if _, err := root.Lstat("plugins/notes"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("profile %q changed installation: %v", profile, err)
		}
	}
	t.Setenv("TUKTUK_PROFILE", "connected")
	if err := transformCommand(root, grant); err != nil {
		t.Fatal(err)
	}
	m, err := extensions.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Snapshot(); len(got) != 1 || got[0].Text != "body" {
		t.Fatalf("explicit grant did not produce transformed text: %+v", got)
	}
	t.Setenv("TUKTUK_PROFILE", "air-gapped")
	if err := transformCommand(root, revoke); err == nil {
		t.Fatal("locked profile accepted an extension command")
	}
	t.Setenv("TUKTUK_PROFILE", "connected")
	if err := home.Atomic(root, "plugins/enabled.json", []byte("{")); err != nil {
		t.Fatal(err)
	}
	if err := transformCommand(root, revoke); err != nil {
		t.Fatalf("unrelated config prevented revocation: %v", err)
	}
	if err := root.Remove("plugins/enabled.json"); err != nil {
		t.Fatal(err)
	}
	m, err = extensions.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Snapshot(); len(got) != 0 {
		t.Fatalf("revoked transform returned after restart: %+v", got)
	}
	if _, err := root.Stat("plugins/notes/manifest.json"); err != nil {
		t.Fatal(err)
	}
}
