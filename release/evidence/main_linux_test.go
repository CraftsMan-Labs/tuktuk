package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func fixture(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "candidate")
	data := []byte("#!/bin/sh\nexit 99\n") // Static hashing must not run the candidate.
	if err := os.WriteFile(exe, data, 0700); err != nil {
		t.Fatal(err)
	}
	return []string{
		fmt.Sprintf("%x", sha256.Sum256(data)), exe,
		"../../deploy/linux/tuktuk-restricted.service",
		"../../deploy/linux/tuktuk-air-gapped.service",
	}
}

func TestEvidence(t *testing.T) {
	args := fixture(t)
	var out, again bytes.Buffer
	for _, w := range []*bytes.Buffer{&out, &again} {
		if err := run(args, w); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(out.Bytes(), again.Bytes()) {
		t.Fatal("evidence changed for the same inputs")
	}
	var got report
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Authorized || got.Artifact.SHA256 != args[0] {
		t.Fatalf("unexpected artifact evidence: %+v; authorized=%t", got.Artifact, got.Authorized)
	}
	for i, path := range args[2:] {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		u := got.Units[i]
		if u.Name != filepath.Base(path) || u.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) ||
			strings.Join(u.Lines, "\n")+"\n" != string(data) {
			t.Fatalf("unit evidence does not identify and preserve %s", path)
		}
	}
}

func TestRejectAmbiguousOrTamperedInputs(t *testing.T) {
	args := fixture(t)
	staged := filepath.Dir(args[1])
	for _, tc := range []struct {
		name  string
		alter func(*testing.T, []string) []string
		want  string
	}{
		{"missing unit", func(_ *testing.T, args []string) []string { return args[:3] }, "usage:"},
		{"extra input", func(_ *testing.T, args []string) []string { return append(args, args[3]) }, "usage:"},
		{"invalid digest", func(_ *testing.T, args []string) []string {
			args[0] += "\n"
			return args
		}, "64 lowercase hexadecimal digits"},
		{"swapped units", func(_ *testing.T, args []string) []string {
			args[2], args[3] = args[3], args[2]
			return args
		}, "restricted unit: unit SHA-256"},
		{"duplicate unit", func(_ *testing.T, args []string) []string {
			args[3] = args[2]
			return args
		}, "air-gapped unit: unit SHA-256"},
		{"changed limit", func(t *testing.T, args []string) []string {
			return changedUnit(t, args, 2, "MemoryMax=512M", "MemoryMax=infinity")
		}, "restricted unit: unit SHA-256"},
		{"appended duplicate directive", func(t *testing.T, args []string) []string {
			return changedUnit(t, args, 3, "[Install]", "[Service]\nPrivateNetwork=no\n\n[Install]")
		}, "air-gapped unit: unit SHA-256"},
		{"changed artifact", func(t *testing.T, args []string) []string {
			path := filepath.Join(staged, "changed")
			if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 98\n"), 0700); err != nil {
				t.Fatal(err)
			}
			args[1] = path
			return args
		}, "artifact SHA-256 does not match"},
		{"symlink unit", func(t *testing.T, args []string) []string {
			target, err := filepath.Abs(args[2])
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(staged, "symlink")
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			args[2] = path
			return args
		}, "restricted unit:"},
		{"FIFO artifact", func(t *testing.T, args []string) []string {
			path := filepath.Join(staged, "fifo")
			if err := syscall.Mkfifo(path, 0600); err != nil {
				t.Fatal(err)
			}
			args[1] = path
			return args
		}, "is not a regular file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := run(tc.alter(t, append([]string(nil), args...)), &out)
			if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
				t.Fatalf("got stdout %q and error %v; want no evidence and an error containing %q", &out, err, tc.want)
			}
		})
	}
}

func changedUnit(t *testing.T, args []string, index int, before, after string) []string {
	t.Helper()
	data, err := os.ReadFile(args[index])
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(data), before, after, 1)
	if changed == string(data) {
		t.Fatalf("missing directive %q to tamper with", before)
	}
	args[index] = filepath.Join(t.TempDir(), filepath.Base(args[index]))
	if err := os.WriteFile(args[index], []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	return args
}
