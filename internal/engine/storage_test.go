package engine

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"tuktuk/internal/home"
	"tuktuk/internal/policy"
	"tuktuk/internal/store"
)

func storageFixtureStart(t *testing.T, root *os.Root, e *Engine, input string) View {
	t.Helper()
	v, err := e.Start(policy.Operator, Start{PlanID: "route", CommandID: "storage", Input: []byte(input)})
	if err != nil {
		t.Fatal(err)
	}
	e.Stop()
	e.Wait()
	return v
}

func storageFixtureExport(t *testing.T, root *os.Root, j *store.Journal, id string) ([]byte, [sha256.Size]byte) {
	t.Helper()
	path := t.TempDir()
	dir, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	// The store encodes a valid chain independently of engine semantics.
	digest, err := j.ExportArchive(root, id, dir, "run.archive")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(path, "run.archive"))
	if err != nil {
		t.Fatal(err)
	}
	return data, digest
}

func TestStorageRejectsUnrestorableHistories(t *testing.T) {
	for _, tc := range []struct {
		name, input     string
		forge, conflict bool
	}{
		{name: "pending", input: `{"priority":"high"}`},
		{name: "invalid transition", input: `{"priority":"low"}`, forge: true},
		{name: "duplicate command identity", input: `{"priority":"low"}`, conflict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, e := setup(t)
			v := storageFixtureStart(t, root, e, tc.input)
			j := e.runs[v.ID].history
			if tc.forge {
				if _, err := j.Append(root, v.ID, "invalid.transition", struct{}{}); err != nil {
					t.Fatal(err)
				}
			}
			data, digest := storageFixtureExport(t, root, j, v.ID)
			dest, destEngine := setup(t)
			if tc.conflict {
				storageFixtureStart(t, dest, destEngine, tc.input)
			} else {
				destEngine.Stop()
				destEngine.Wait()
			}
			if _, err := RestoreStorage(dest, bytes.NewReader(data), digest); err == nil {
				t.Fatal("restored unsafe history despite valid archive digest and event chain")
			}
			if _, err := dest.Lstat("runs/" + v.ID); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("failed restore published a run", err)
			}
		})
	}
}

func TestStorageHonorsQuotaWithoutRepairing(t *testing.T) {
	root, e := setup(t)
	v := storageFixtureStart(t, root, e, `{"priority":"low"}`)
	j := e.runs[v.ID].history
	data, digest := storageFixtureExport(t, root, j, v.ID)
	path := "runs/" + v.ID + "/events.jsonl"
	f, err := root.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString(`{"seq":`)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		t.Fatal(err)
	}
	if err := VerifyStorage(root); err == nil {
		t.Fatal("storage verify accepted a torn tail")
	}
	if info, err := root.Stat(path); err != nil || info.Size() != j.DiskBytes()+int64(len(`{"seq":`)) {
		t.Fatal("storage verify mutated a torn tail", err)
	}

	dest, err := home.Open(t.TempDir() + "/restore")
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	limits := func(memory, journal int64) {
		t.Helper()
		if err := home.Atomic(dest, "limits.json", fmt.Appendf(nil, `{"version":1,"maxMemoryBytes":%d,"maxJournalBytes":%d}`, memory, journal)); err != nil {
			t.Fatal(err)
		}
	}
	limits(1<<40, int64(len(data)))
	if _, err := RestoreStorage(dest, bytes.NewReader(data), digest); !errors.Is(err, store.ErrCapacity) {
		t.Fatal("restore failed to reserve space for the guard", err)
	}
	limits(1, 1<<30)
	if err := VerifyStorage(dest); !errors.Is(err, store.ErrCapacity) {
		t.Fatal("verification ignored the service memory limit", err)
	}
	if _, err := RestoreStorage(dest, bytes.NewReader(data), digest); !errors.Is(err, store.ErrCapacity) {
		t.Fatal("restore ignored the service memory limit", err)
	}
	if _, err := dest.Lstat("runs/" + v.ID); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("quota failure published a run", err)
	}
	limits(1<<40, 1<<30)
	if id, err := RestoreStorage(dest, bytes.NewReader(data), digest); err != nil || id != v.ID {
		t.Fatal("restore failed after the limit was raised", id, err)
	}
}
