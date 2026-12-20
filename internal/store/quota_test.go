package store

import (
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"sync/atomic"
	"testing"

	"tuktuk/internal/home"
)

func TestConcurrentExactJournalCapacity(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/quota")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := home.Dir(root, "runs"); err != nil {
		t.Fatal(err)
	}
	var sample Journal
	payload := struct{ Message string }{"synthetic"}
	if _, err := sample.Append(root, fmt.Sprintf("%032x", 0), "sample", payload); err != nil {
		t.Fatal(err)
	}
	const slots = 3
	var budget Quota
	budget.remaining.Store(slots * sample.DiskBytes())
	var wg sync.WaitGroup
	var accepted atomic.Int32
	for i := 1; i <= 12; i++ {
		wg.Go(func() {
			id := fmt.Sprintf("%032x", i)
			var journal Journal
			journal.SetQuota(&budget)
			_, err := journal.Append(root, id, "sample", payload)
			if err == nil {
				accepted.Add(1)
				return
			}
			if !errors.Is(err, ErrCapacity) {
				t.Error(err)
			}
			if _, err := root.Stat("runs/" + id); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("rejected run left files: %v", err)
			}
		})
	}
	wg.Wait()
	if accepted.Load() != slots {
		t.Fatal("wrong number of committed records", accepted.Load())
	}
}

func TestInvalidLimitsCannotDisableAdmission(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/quota")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, raw := range []string{
		`null`, `{"version":1,"maxMemoryBytes":1}`, `{"version":2,"maxMemoryBytes":1,"maxJournalBytes":1}`,
		`{"version":1,"maxMemoryBytes":0,"maxJournalBytes":1}`, `{"version":1,"maxMemoryBytes":1,"maxJournalBytes":-1}`,
		`{"version":1,"maxMemoryBytes":1,"maxJournalBytes":1,"unknown":true}`,
	} {
		if err := home.Atomic(root, "limits.json", []byte(raw)); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenQuota(root); err == nil {
			t.Error("accepted invalid quota", raw)
		}
	}
}
