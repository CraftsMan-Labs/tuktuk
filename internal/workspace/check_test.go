package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	checkTestInput = "reviewed bytes\n\x00\xff"
	checkTestArg   = "literal spaces; $(false)"
)

func TestCheckValid(t *testing.T) {
	valid := Check{Path: "/opt/checker", Args: []string{"", checkTestArg}, SHA256: strings.Repeat("a", sha256.Size*2)}
	if !valid.Valid() {
		t.Fatal("rejected fixed absolute checker configuration")
	}
	atLimit := valid
	atLimit.Path = "/" + strings.Repeat("p", 4094)
	atLimit.Args = make([]string, 32)
	atLimit.Args[0] = strings.Repeat("a", 2048)
	atLimit.Args[1] = strings.Repeat("b", 2048)
	if !atLimit.Valid() {
		t.Fatal("rejected checker configuration at its limits")
	}
	for name, check := range map[string]Check{
		"relative path": {Path: "opt/checker", SHA256: valid.SHA256},
		"nul path":      {Path: "/opt/checker\x00", SHA256: valid.SHA256},
		"nul argument":  {Path: valid.Path, Args: []string{"arg\x00"}, SHA256: valid.SHA256},
		"uppercase":     {Path: valid.Path, SHA256: strings.ToUpper(valid.SHA256)},
		"short digest":  {Path: valid.Path, SHA256: valid.SHA256[1:]},
		"nonhex digest": {Path: valid.Path, SHA256: "g" + valid.SHA256[1:]},
		"long path":     {Path: atLimit.Path + "p", SHA256: valid.SHA256},
		"too many args": {Path: valid.Path, Args: make([]string, 33), SHA256: valid.SHA256},
		"long argv":     {Path: valid.Path, Args: []string{atLimit.Args[0], atLimit.Args[1] + "b"}, SHA256: valid.SHA256},
	} {
		if check.Valid() {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestCheckRun(t *testing.T) {
	t.Setenv("TUKTUK_TEST_CHECK_SECRET", "not for the checker")
	c := checkForTest(t, "clean", checkTestArg)
	got, err := c.Run(t.Context(), []byte(checkTestInput))
	if err != nil || got != "check passed" {
		t.Fatalf("clean check: got %q, %v", got, err)
	}

	c.Args[3] = "fail"
	got, err = c.Run(t.Context(), nil)
	if err != nil || got != "check failed" {
		t.Fatalf("nonzero exit: got %q, %v", got, err)
	}

	first := "0"
	if c.SHA256[0] == '0' {
		first = "1"
	}
	c.SHA256 = first + c.SHA256[1:]
	got, err = c.Run(t.Context(), nil)
	if err == nil || got != "" {
		t.Fatalf("wrong digest: got %q, %v", got, err)
	}
}

func TestCheckRejectsScript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "check")
	script := []byte("#!/bin/sh\nexit 0\n")
	if err := os.WriteFile(path, script, 0700); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(script)
	c := Check{Path: path, SHA256: hex.EncodeToString(digest[:])}
	got, err := c.Run(t.Context(), nil)
	if err == nil || got != "" {
		t.Fatalf("pinned script: got %q, %v", got, err)
	}
}

func TestCheckRejectsUnsafeExecutableMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "check")
	content := []byte("not ELF, so executable mode must be rejected first")
	if err := os.WriteFile(path, content, 0o700); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(content)
	c := Check{Path: path, SHA256: hex.EncodeToString(digest[:])}
	for _, tc := range []struct {
		name string
		mode os.FileMode
	}{
		{"setuid", os.ModeSetuid},
		{"setgid", os.ModeSetgid},
		{"group writable", 0o020},
		{"world writable", 0o002},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Chmod(path, 0o700|tc.mode); err != nil {
				t.Fatal(err)
			}
			got, err := c.Run(t.Context(), nil)
			if !errors.Is(err, errUnsafeCheckMode) || got != "" {
				t.Fatalf("unsafe check mode: got %q, %v", got, err)
			}
		})
	}
}

func TestCheckRunCancel(t *testing.T) {
	ready := filepath.Join(t.TempDir(), "ready")
	c := checkForTest(t, "block", ready)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type result struct {
		observation string
		err         error
	}
	done := make(chan result, 1)
	go func() {
		got, err := c.Run(ctx, nil)
		done <- result{got, err}
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case r := <-done:
			t.Fatalf("check finished before cancellation: %q, %v", r.observation, r.err)
		case <-ticker.C:
			if _, err := os.Stat(ready); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				t.Fatal(err)
			}
		}
		break
	}
	cancel()
	r := <-done
	if !errors.Is(r.err, context.Canceled) || r.observation != "" {
		t.Fatalf("canceled check: got %q, %v", r.observation, r.err)
	}
}

func TestCheckRunTimeout(t *testing.T) {
	c := checkForTest(t, "block")
	got, err := c.Run(t.Context(), nil)
	if !errors.Is(err, context.DeadlineExceeded) || got != "" {
		t.Fatalf("timed out check: got %q, %v", got, err)
	}
}

func checkForTest(t *testing.T, args ...string) Check {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		t.Fatal(err)
	}
	argv := append([]string{"-test.run=^TestCheckExecutable$", "--", "check-helper"}, args...)
	return Check{Path: path, Args: argv, SHA256: hex.EncodeToString(hash.Sum(nil))}
}

func TestCheckExecutable(t *testing.T) {
	if len(os.Args) < 5 || os.Args[2] != "--" || os.Args[3] != "check-helper" {
		return
	}
	switch os.Args[4] {
	case "clean":
		if env := os.Environ(); len(env) != 0 {
			t.Fatal("checker inherited environment")
		}
		wd, err := os.Getwd()
		if err != nil || wd != "/" {
			t.Fatalf("checker working directory: %q, %v", wd, err)
		}
		pgid, err := syscall.Getpgid(0)
		if err != nil || pgid != os.Getpid() {
			t.Fatalf("checker process group: %d, %v", pgid, err)
		}
		path, err := os.Executable()
		if err != nil || os.Args[0] != path || len(os.Args) != 6 || os.Args[5] != checkTestArg {
			t.Fatalf("checker argv: %q, %v", os.Args, err)
		}
		data, err := io.ReadAll(os.Stdin)
		if err != nil || string(data) != checkTestInput {
			t.Fatalf("checker stdin: %q, %v", data, err)
		}
		_, _ = io.WriteString(os.Stdout, "ignored stdout")
		_, _ = io.WriteString(os.Stderr, "ignored stderr")
	case "fail":
		os.Exit(7)
	case "block":
		if len(os.Args) == 6 {
			if err := os.WriteFile(os.Args[5], nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(5 * time.Second)
	default:
		t.Fatal("invalid checker helper mode")
	}
}
