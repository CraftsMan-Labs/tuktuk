package home

import (
	"os"
	"testing"
)

func TestPrivateTree(t *testing.T) {
	base := t.TempDir()
	path := base + "/private"
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := Dir(r, "data"); err != nil {
		t.Fatal(err)
	}
	if err := Atomic(r, "data/state", []byte("old")); err != nil {
		t.Fatal(err)
	}
	if err := Atomic(r, "data/state", []byte("new")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, base+"/link"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{base + "/link", base + "/link/nested"} {
		if root, err := Open(p); err == nil {
			root.Close()
			t.Errorf("followed %s", p)
		}
	}
	for p, mode := range map[string]os.FileMode{".": 0700, "data": 0700, "data/state": 0600} {
		info, err := r.Stat(p)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("wrong permissions on %s", p)
		}
	}
	if err := r.Symlink("data", "via"); err != nil {
		t.Fatal(err)
	}
	if err := r.Symlink("data/state", "file"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"via/state", "file", "../state", "/data/state"} {
		if _, err := Read(r, p, 10); err == nil {
			t.Errorf("read %s", p)
		}
		if err := Atomic(r, p, []byte("x")); err == nil {
			t.Errorf("wrote %s", p)
		}
	}
	if data, err := Read(r, "data/state", 3); err != nil || string(data) != "new" {
		t.Fatal(string(data), err)
	}
	if _, err := Read(r, "data/state", 2); err == nil {
		t.Error("ignored size bound")
	}
}
