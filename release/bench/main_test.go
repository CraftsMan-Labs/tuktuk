package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestNearestRank(t *testing.T) {
	var samples [serialRuns]time.Duration
	for i := range samples {
		samples[i] = time.Duration(i+1) * time.Millisecond
	}
	if p50, p95 := nearestRank(samples[:], 50), nearestRank(samples[:], 95); p50 != 12*time.Millisecond || p95 != 23*time.Millisecond {
		t.Fatalf("got p50 %v and p95 %v; want 12ms and 23ms", p50, p95)
	}
}

func TestRejectNonLoopbackAddress(t *testing.T) {
	for _, address := range []string{"192.0.2.1:12345", "0.0.0.0:12345", "127.0.0.1:0", "localhost:12345", "127.0.0.1:12345@192.0.2.1:80"} {
		if loopbackAddress(address) {
			t.Errorf("accepted invalid server address %q", address)
		}
	}
	if !loopbackAddress("127.0.0.1:12345") {
		t.Error("rejected TukTuk's loopback address format")
	}
}

func TestReplayRejectsChangedOrMissingEvents(t *testing.T) {
	before := runView{
		summary: summary{ID: "run", PlanID: planID, Status: "completed"},
		LastSeq: 3,
		Events:  []event{{Seq: 1, Hash: "first"}, {Seq: 2, Hash: "second"}, {Seq: 3, Hash: "third"}},
	}
	after := before
	after.Events = slices.Clone(before.Events)
	after.Events[1].Hash = "changed"
	if compareHistory(before, after) == nil {
		t.Error("accepted changed history with matching event count")
	}
	after.Events = before.Events[:2]
	if compareHistory(before, after) == nil {
		t.Error("accepted truncated history with matching last sequence")
	}
}

func TestFootprintCountsOnlyRegularFiles(t *testing.T) {
	home := t.TempDir()
	runDir := filepath.Join(home, "runs", "sample")
	if err := os.MkdirAll(runDir, 0700); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(runDir, "events.jsonl")
	for file, data := range map[string]string{journal: "journal", filepath.Join(home, "audit.jsonl"): "audit", filepath.Join(home, "config.json"): "{}"} {
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(journal, filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	got, err := dataBytes(t.Context(), home)
	if want := (footprint{HomeBytes: 14, RunJournalBytes: 7, AuditBytes: 5}); err != nil || got != want {
		t.Fatalf("dataBytes = %+v, %v; want %+v", got, err, want)
	}
}
