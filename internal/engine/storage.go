package engine

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"time"

	"tuktuk/internal/store"
)

func archiveTerminal(r *run) bool { return r.tasks[0].Terminal != 0 }

func (e *Engine) replayStorageEvent(id string, j *store.Journal, event store.Event) error {
	if err := e.quota.Admit(int64(len(event.Payload))); err != nil {
		return err
	}
	return e.replayEvent(id, j, event)
}

func replayStorage(root *os.Root) (*Engine, error) {
	e := replayEngine(root)
	quota, err := store.OpenQuota(root)
	if err != nil {
		return nil, err
	}
	if err := quota.Admit(0); err != nil {
		return nil, err
	}
	e.quota = quota
	if err := store.Inspect(root, e.replayStorageEvent); err != nil {
		return nil, err
	}
	for id, r := range e.runs {
		if r.history.Compacted() && !archiveTerminal(r) {
			return nil, fmt.Errorf("run %s: archive contains nonterminal work", id)
		}
	}
	return e, nil
}

// VerifyStorage validates recorded transitions without recovering tails,
// loading live dispatch grants or starting engine workers.
func VerifyStorage(root *os.Root) error {
	_, err := replayStorage(root)
	return err
}

// CompactStorage compacts terminal runs last written before cutoff. Its caller
// must hold the exclusive offline maintenance lock.
func CompactStorage(root *os.Root, cutoff time.Time) (int, error) {
	e, err := replayStorage(root)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, id := range slices.Sorted(maps.Keys(e.runs)) {
		r := e.runs[id]
		if !archiveTerminal(r) {
			continue
		}
		changed, err := r.history.Compact(root, id, cutoff)
		if changed {
			count++
		}
		if err != nil {
			return count, fmt.Errorf("run %s: %w", id, err)
		}
	}
	return count, nil
}

// ExportStorage makes a portable archive for one terminal run. The caller
// must hold the exclusive offline maintenance lock.
func ExportStorage(root *os.Root, id string, dest *os.File, name string) ([sha256.Size]byte, error) {
	e, err := replayStorage(root)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	r := e.runs[id]
	if r == nil {
		return [sha256.Size]byte{}, ErrMissing
	}
	if !archiveTerminal(r) {
		return [sha256.Size]byte{}, errors.New("cannot export a nonterminal run")
	}
	return r.history.ExportArchive(root, id, dest, name)
}

// RestoreStorage verifies the independent digest and candidate replay against
// every existing run (including command identities) before installing it.
// The caller must hold the exclusive offline maintenance lock.
func RestoreStorage(root *os.Root, source io.Reader, digest [sha256.Size]byte) (string, error) {
	e, err := replayStorage(root)
	if err != nil {
		return "", err
	}
	for _, r := range e.runs {
		if err := e.quota.Reserve(r.history.DiskBytes()); err != nil {
			return "", err
		}
	}
	return store.RestoreArchive(root, source, digest, func(id string, j *store.Journal, event store.Event) error {
		if event.Seq == 1 && e.runs[id] != nil {
			return ErrConflict
		}
		return e.replayStorageEvent(id, j, event)
	}, func(id string, diskBytes int64) error {
		if !archiveTerminal(e.runs[id]) {
			return errors.New("cannot restore a nonterminal run")
		}
		return e.quota.Reserve(diskBytes)
	})
}
