package main

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"os/exec"
	"syscall"
	"testing"

	"tuktuk/internal/audit"
)

func TestAuditCommands(t *testing.T) {
	if os.Getenv("TUKTUK_AUDIT_CHILD") == "1" {
		if err := run([]string{"audit", os.Getenv("TUKTUK_AUDIT_OP")}); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TUKTUK_HOME", dir)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	log, err := audit.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Record("restricted", "run.start", 200); err != nil {
		t.Fatal(err)
	}
	invoke := func(op string, input []byte) ([]byte, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAuditCommands$")
		cmd.Env = append(os.Environ(), "TUKTUK_AUDIT_CHILD=1", "TUKTUK_AUDIT_OP="+op)
		cmd.Stdin = bytes.NewReader(input)
		return cmd.CombinedOutput()
	}
	anchor, err := invoke("checkpoint", nil)
	var cp audit.Checkpoint
	if err != nil || json.Unmarshal(anchor, &cp) != nil || cp.Seq != 1 {
		t.Fatal(string(anchor), err)
	}
	if err := log.Record("restricted", "run.cancel", 403); err != nil {
		t.Fatal(err)
	}
	if out, err := invoke("verify", anchor); err != nil {
		t.Fatal(string(out), err)
	}
	cp.Seq++
	bad, err := json.Marshal(cp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := invoke("verify", bad); err == nil {
		t.Fatal("accepted mismatched checkpoint")
	}
	lock, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err := auditCommand(root, []string{"checkpoint"}); err == nil {
		t.Fatal("read live writer's checkpoint")
	}
}
