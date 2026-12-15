package extensions

import (
	"archive/zip"
	"bytes"
	"os"
	"strings"
	"testing"
	"tuktuk/internal/home"
)

const meta = `{"version":1,"id":"notes","permissions":["ui:inspector"]}`
const panel = `{"slot":"app.inspector","title":"Notes","text":"original"}`

func manager(t *testing.T) *Manager {
	t.Helper()
	r, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	m, err := Open(r)
	if err != nil {
		t.Fatal(err)
	}
	return m
}
func put(t *testing.T, m *Manager, path, data string) {
	t.Helper()
	if err := home.Atomic(m.root, path, []byte(data)); err != nil {
		t.Fatal(err)
	}
}
func enabled(t *testing.T) *Manager {
	m := manager(t)
	if err := home.Dir(m.root, "imports/notes"); err != nil {
		t.Fatal(err)
	}
	put(t, m, "imports/notes/manifest.json", meta)
	put(t, m, "imports/notes/ui.json", panel)
	if err := m.Enable("notes"); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestReload(t *testing.T) {
	m := enabled(t)
	before, ch := m.Snapshot()
	if len(before) != 1 || before[0].Text != "original" {
		t.Fatal(before)
	}
	put(t, m, "plugins/notes/ui.json", strings.Replace(panel, "original", "<b>new</b>", 1))
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch:
	default:
		t.Fatal("no invalidation")
	}
	for _, bad := range []string{"{", strings.Replace(panel, "title", "html", 1), panel + strings.Repeat(" ", fileLimit)} {
		put(t, m, "plugins/notes/ui.json", bad)
		m.Reload()
		got, _ := m.Snapshot()
		if len(got) != 1 || got[0].Text != "<b>new</b>" {
			t.Fatal("lost last good version")
		}
	}
	put(t, m, "plugins/notes/manifest.json", strings.Replace(meta, "ui:inspector", "files:read", 1))
	put(t, m, "plugins/notes/ui.json", panel)
	m.Reload()
	archive, err := m.Export("notes")
	if err != nil {
		t.Fatal(err)
	}
	s, err := unpack(archive)
	if err != nil || s.widget.Text != "<b>new</b>" {
		t.Fatal("exported unvalidated files", err)
	}
	put(t, m, registryPath, `{"version":1,"plugins":[]}`)
	m.Reload()
	if got, _ := m.Snapshot(); len(got) != 0 {
		t.Fatal("grant not revoked")
	}
	if _, err = m.Export("notes"); err == nil {
		t.Fatal("exported revoked plugin")
	}
}

func TestPackage(t *testing.T) {
	src, dst := enabled(t), manager(t)
	data, err := src.Export("notes")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = dst.Import(data); err != nil {
		t.Fatal(err)
	}
	if _, err = dst.Import(data); err == nil {
		t.Fatal("replaced import")
	}
	if got, _ := dst.Snapshot(); len(got) != 0 {
		t.Fatal("auto-activated")
	}
	if err = dst.Enable("notes"); err != nil {
		t.Fatal(err)
	}
	if _, err = dst.Import(data); err == nil {
		t.Fatal("replaced plugin")
	}
	m, err := Open(dst.root)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Snapshot(); len(got) != 1 || got[0].Text != "original" {
		t.Fatal(got)
	}
	if err = m.root.Rename("plugins/notes/ui.json", "plugins/notes/other"); err != nil {
		t.Fatal(err)
	}
	if err = m.root.Symlink("other", "plugins/notes/ui.json"); err != nil {
		t.Fatal(err)
	}
	m, err = Open(dst.root)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Snapshot(); len(got) != 0 {
		t.Fatal("symlink followed")
	}
}

func TestUnsafeArchives(t *testing.T) {
	desc := `{"version":1,"id":"notes","files":{"manifest.json":"` + checksum([]byte(meta)) + `","ui.json":"` + checksum([]byte(panel)) + `"}}`
	for _, tc := range []struct {
		name, ui, descriptor string
		mode                 os.FileMode
	}{
		{"/ui.json", panel, desc, 0600}, {"../ui.json", panel, desc, 0600}, {"run.js", panel, desc, 0600}, {"manifest.json", panel, desc, 0600}, {"ui.json", panel, desc, os.ModeSymlink | 0600}, {"ui.json", panel + " ", desc, 0600}, {"ui.json", panel, strings.Replace(desc, "version\":1", "version\":2", 1), 0600}, {"ui.json", strings.Repeat("a", MaxArchive+1), desc, 0600},
	} {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		for _, file := range [][2]string{{"package.json", tc.descriptor}, {"manifest.json", meta}, {tc.name, tc.ui}} {
			h := &zip.FileHeader{Name: file[0], Method: zip.Deflate}
			h.SetMode(tc.mode)
			w, err := z.CreateHeader(h)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = w.Write([]byte(file[1])); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := unpack(buf.Bytes()); err == nil {
			t.Errorf("accepted unsafe archive: %s", tc.name)
		}
	}
}
