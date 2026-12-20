package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/policy"
)

const storagePlan = `{"version":1,"id":"storage","start":"check","steps":[{"id":"check","type":"branch","field":"wait","equals":true,"onTrue":"hold","onFalse":"done"},{"id":"hold","type":"approval","prompt":"Proceed?","onApprove":"done"},{"id":"done","type":"end"}]}`

func TestStorageCLI(t *testing.T) {
	if os.Getenv("TUKTUK_STORAGE_EXPORT_CHILD") == "1" {
		if err := run(os.Args[3:]); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	path := filepath.Join(t.TempDir(), "service")
	t.Setenv("TUKTUK_HOME", path)
	root, err := home.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	e, err := engine.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := home.Atomic(root, "workflows/storage.json", []byte(storagePlan)); err != nil {
		t.Fatal(err)
	}
	start := func(command, input, want string) (engine.Start, engine.View) {
		t.Helper()
		request := engine.Start{PlanID: "storage", CommandID: command, Input: []byte(input)}
		v, err := e.Start(policy.Operator, request)
		if err != nil || v.Status != want {
			t.Fatalf("start %s: status=%s err=%v", command, v.Status, err)
		}
		return request, v
	}
	request, old := start("old", `{"wait":false}`, "completed")
	_, pending := start("pending", `{"wait":true}`, "pending")
	_, fresh := start("fresh", `{"wait":false}`, "completed")
	e.Stop()
	e.Wait()
	day := time.Now().Add(-72 * time.Hour)
	for _, id := range []string{old.ID, pending.ID} {
		if err := os.Chtimes(filepath.Join(path, "runs", id, "events.jsonl"), day, day); err != nil {
			t.Fatal(err)
		}
	}
	lock, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"storage", "compact", "2"}); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatal("storage accepted a locked home", err)
	}
	lock.Close()
	if err := run([]string{"storage", "verify"}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"storage", "compact", "2"}); err != nil {
		t.Fatal(err)
	}
	if info, err := root.Stat("runs/" + old.ID + "/events.archive"); err != nil || info.Mode() != 0600 {
		t.Fatal("old terminal run was not privately compacted", err)
	}
	for _, id := range []string{pending.ID, fresh.ID} {
		if _, err := root.Lstat("runs/" + id + "/events.archive"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("retained pending or fresh run was compacted", err)
		}
	}
	assertDuplicate := func(root *os.Root) {
		t.Helper()
		e, err := engine.Open(root)
		if err != nil {
			t.Fatal(err)
		}
		defer e.Stop()
		got, err := e.Start(policy.Operator, request)
		if err != nil || got.ID != old.ID || got.Status != "completed" || !reflect.DeepEqual(got.Events, old.Events) {
			t.Fatal("restart lost archived command identity or history", err)
		}
	}
	assertDuplicate(root)
	outDir := t.TempDir()
	archive := filepath.Join(outDir, "run.archive")
	cmd := exec.Command(os.Args[0], "-test.run=^TestStorageCLI$", "--", "storage", "export", old.ID, archive)
	cmd.Env = append(os.Environ(), "TUKTUK_STORAGE_EXPORT_CHILD=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(string(out), err)
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.TrimSpace(string(out))
	if digest != fmt.Sprintf("%x", sha256.Sum256(data)) {
		t.Fatal("export did not report digest of the published bytes", digest)
	}
	if err := run([]string{"storage", "export", old.ID, archive}); !errors.Is(err, fs.ErrExist) {
		t.Fatal("export overwrote an existing file", err)
	}
	if err := run([]string{"storage", "export", pending.ID, filepath.Join(outDir, "pending.archive")}); err == nil {
		t.Fatal("export accepted nonterminal work")
	}
	symlinkDir := filepath.Join(t.TempDir(), "backups")
	if err := os.Symlink(outDir, symlinkDir); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"storage", "export", old.ID, filepath.Join(symlinkDir, "link.archive")}); err == nil {
		t.Fatal("export accepted a symlinked directory")
	}
	if err := run([]string{"storage", "export", old.ID, filepath.Join(path, "internal.archive")}); err == nil {
		t.Fatal("export wrote into the source home")
	}
	shared := t.TempDir()
	if err := os.Chmod(shared, 0777); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"storage", "export", old.ID, filepath.Join(shared, "run.archive")}); err == nil {
		t.Fatal("export accepted a directory other users can write")
	}
	backup := filepath.Join(t.TempDir(), "restored")
	t.Setenv("TUKTUK_HOME", backup)
	if err := run([]string{"storage", "restore", archive, strings.Repeat("0", 64)}); err == nil {
		t.Fatal("restore accepted a wrong independent digest")
	}
	link := filepath.Join(outDir, "input-link.archive")
	if err := os.Symlink(archive, link); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"storage", "restore", link, digest}); err == nil {
		t.Fatal("restore followed an archive symlink")
	}
	if err := run([]string{"storage", "restore", archive, digest}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"storage", "restore", archive, digest}); err == nil {
		t.Fatal("restore replaced an existing run")
	}
	if err := run([]string{"storage", "verify"}); err != nil {
		t.Fatal(err)
	}
	restored, err := home.Open(backup)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	assertDuplicate(restored)
}
