package engine

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"tuktuk/internal/home"
	"tuktuk/internal/policy"
	"tuktuk/internal/store"
)

func snapshotEvents(t testing.TB, e *Engine, id string) []store.Event {
	t.Helper()
	v, _, err := e.Snapshot(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	return v.Events
}

func historicalRun(t testing.TB, waits int) (*os.Root, *Engine, string, SignalRequest) {
	t.Helper()
	root, err := home.Open(t.TempDir() + "/home")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	e, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	var workflow strings.Builder
	workflow.WriteString(`{"version":1,"id":"history","start":"wait-0","steps":[`)
	for i := range waits {
		next := fmt.Sprintf("wait-%d", i+1)
		if i+1 == waits {
			next = "done"
		}
		fmt.Fprintf(&workflow, `{"id":"wait-%d","type":"signal","signal":"received","key":"key-%d","onSignal":%q},`, i, i, next)
	}
	workflow.WriteString(`{"id":"done","type":"end"}]}`)
	if err := home.Atomic(root, "workflows/history.json", []byte(workflow.String())); err != nil {
		t.Fatal(err)
	}
	v, err := e.Start(policy.Operator, Start{"history", []byte(`{}`), "first"})
	if err != nil {
		t.Fatal(err)
	}
	receipt := SignalRequest{TaskID: v.ID, Signal: "received", Version: 1, Value: jsontext.Value(`{"private":"` + strings.Repeat("private-value", 512) + `"}`)}
	for i := range waits {
		receipt.Key, receipt.CommandID = fmt.Sprintf("key-%d", i), fmt.Sprintf("send-%d", i)
		result, _, err := e.Signal(policy.Operator, v.ID, receipt)
		if err != nil || result != "delivered" {
			t.Fatalf("signal %d = %q, %v", i, result, err)
		}
	}
	return root, e, v.ID, receipt
}

func TestHistoryTerminalPages(t *testing.T) {
	root, e, id, receipt := historicalRun(t, 43)
	full, _, err := e.Snapshot(id, 0)
	if err != nil || full.Status != "completed" || full.LastSeq != 131 || len(full.Events) != full.LastSeq {
		t.Fatalf("terminal snapshot: status=%s last=%d count=%d error=%v", full.Status, full.LastSeq, len(full.Events), err)
	}
	for _, event := range full.Events {
		if bytes.Contains(event.Payload, []byte("private-value")) {
			t.Fatalf("private signal leaked from event %d", event.Seq)
		}
	}
	for _, restart := range []bool{false, true} {
		if restart {
			e, err = Open(root)
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, after := range []int{0, 128, 131} {
			page, changed, err := e.Page(id, after, 128)
			want := full.Events[after:min(after+128, full.LastSeq)]
			if err != nil || changed == nil || page.Status != full.Status || page.LastSeq != full.LastSeq || !reflect.DeepEqual(page.Events, want) {
				t.Fatalf("page %d after restart=%t: status=%s last=%d count=%d error=%v", after, restart, page.Status, page.LastSeq, len(page.Events), err)
			}
			if len(page.Events) != 0 {
				page.Events[0].Payload[0] = '['
			}
		}
		result, duplicate, err := e.Signal(policy.Operator, id, receipt)
		if err != nil || result != "duplicate" || duplicate.LastSeq != full.LastSeq || !reflect.DeepEqual(duplicate.Events, full.Events) {
			t.Fatalf("duplicate command after restart=%t: result=%q last=%d error=%v", restart, result, duplicate.LastSeq, err)
		}
	}
	for _, cursor := range [][2]int{{-1, 1}, {132, 1}, {0, 0}, {0, 129}} {
		if _, changed, err := e.Page(id, cursor[0], cursor[1]); !errors.Is(err, ErrInvalid) || changed != nil {
			t.Fatalf("page cursor %v returned %v", cursor, err)
		}
	}
	if _, _, err := e.Page("not-found", 0, 1); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
}

func TestHistoryConcurrentSnapshots(t *testing.T) {
	_, e := setup(t)
	started, err := e.Start(policy.Operator, Start{"route", []byte(`{"priority":"high"}`), "start"})
	if err != nil {
		t.Fatal(err)
	}
	initial, changed, err := e.Page(started.ID, 0, 1)
	if err != nil || initial.LastSeq != 3 || len(initial.Events) != 1 {
		t.Fatal(initial.LastSeq, len(initial.Events), err)
	}
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			for range 8 {
				v, _, err := e.Snapshot(started.ID, 1)
				if err != nil || v.LastSeq < 3 || v.LastSeq > 5 || len(v.Events) != v.LastSeq-1 {
					t.Errorf("inconsistent committed prefix: last=%d count=%d error=%v", v.LastSeq, len(v.Events), err)
					return
				}
				for i, event := range v.Events {
					if event.Seq != i+2 {
						t.Errorf("event %d has seq %d", i, event.Seq)
					}
				}
			}
		})
	}
	finished, err := e.Decide(policy.Operator, started.ID, Decision{started.ID, "review", 3, "approve", "yes"})
	readers.Wait()
	if err != nil || finished.LastSeq != 5 {
		t.Fatal(finished.LastSeq, err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("slow reader missed a commit after its first page")
	}
	tail, _, err := e.Page(started.ID, initial.Events[0].Seq, 8)
	if err != nil || tail.LastSeq != finished.LastSeq || !reflect.DeepEqual(tail.Events, finished.Events[1:]) {
		t.Fatal("stream could not resume from the last event it read", err)
	}
}

func TestHistoryReadRejectsChangedRecords(t *testing.T) {
	root, e := setup(t)
	v, err := e.Start(policy.Operator, Start{"route", []byte(`{"priority":"low"}`), "start"})
	if err != nil {
		t.Fatal(err)
	}
	path := "runs/" + v.ID + "/events.jsonl"
	data, err := root.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(data, []byte(`"input":{"priority":"low"}`), []byte(`"input":{"priority":"bad"}`), 1)
	if bytes.Equal(data, changed) {
		t.Fatal("test did not modify the creation event")
	}
	if err := root.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	if page, wake, err := e.Page(v.ID, 0, 1); err == nil || page.LastSeq != 0 || wake != nil {
		t.Fatal("page accepted changed journal bytes", page.LastSeq, err)
	}
	unaffected, _, err := e.Page(v.ID, 1, 1)
	if err != nil || !reflect.DeepEqual(unaffected.Events, v.Events[1:2]) {
		t.Fatal("page read records before its cursor", err)
	}
	if _, _, err := e.Snapshot(v.ID, 0); err == nil {
		t.Fatal("full snapshot accepted changed journal bytes")
	}
	if after, err := root.ReadFile(path); err != nil || !bytes.Equal(after, changed) {
		t.Fatal("reader modified the journal", err)
	}
}

func TestHistoryValidatesEveryRunBeforeRecoveryWork(t *testing.T) {
	root, _ := setup(t)
	const first, last = "00000000000000000000000000000001", "00000000000000000000000000000002"
	input := jsontext.Value(`{"priority":"low"}`)
	hash, err := digest("route", input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(root, first, nil, "run.created", creation{
		Plan: jsontext.Value(route), Input: input, Actor: policy.Operator, CommandID: "first", Digest: hash, Created: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(root, last, nil, "task.transition", struct{}{}); err != nil {
		t.Fatal(err)
	}
	path := "runs/" + first + "/events.jsonl"
	before, err := root.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if e, err := Open(root); e != nil || err == nil || !strings.Contains(err.Error(), "missing creation event") {
		t.Fatalf("startup accepted the later invalid run: %v", err)
	}
	if after, err := root.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("startup advanced an earlier run before rejecting the later journal", err)
	}
}

func BenchmarkHistory(b *testing.B) {
	_, e, id, _ := historicalRun(b, 16)
	b.Run("page-eight", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, _, err := e.Page(id, 40, 8); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("full-snapshot", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, _, err := e.Snapshot(id, 0); err != nil {
				b.Fatal(err)
			}
		}
	})
}
