package engine

import (
	"bytes"
	"os"
	"testing"

	"tuktuk/internal/policy"
	"tuktuk/internal/store"
)

func TestLegacyPrefixes(t *testing.T) {
	for _, name := range []string{"approve", "reject", "low", "missing"} {
		data, err := os.ReadFile("testdata/" + name + ".jsonl")
		if err != nil {
			t.Fatal(err)
		}
		offset, i := 0, -1
		for line := range bytes.Lines(data) {
			i++
			root, _ := setup(t)
			const id = "0123456789abcdef0123456789abcdef"
			const dir = "runs/" + id
			if err := root.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			offset += len(line)
			prefix := data[:offset]
			if err := root.WriteFile(dir+"/events.jsonl", prefix, 0600); err != nil {
				t.Fatal(err)
			}
			e, err := Open(root)
			if err != nil {
				t.Fatal(name, i, err)
			}
			v, _, err := e.Snapshot(id, 0)
			if err != nil {
				t.Fatal(err)
			}
			if (name == "approve" || name == "reject") && i < 3 {
				if v.Approval == nil || v.Approval.ApprovalSeq != 3 || v.Approval.Prompt != "Proceed?" {
					t.Fatal(v)
				}
				v, err = e.Decide(policy.Operator, id, Decision{id, "review", 3, name, "after-restart"})
				if err != nil {
					t.Fatal(err)
				}
			}
			want := map[string]string{"approve": "completed", "low": "completed", "reject": "rejected", "missing": "failed"}[name]
			if v.Status != want || v.Task.State != want || v.Approval != nil {
				t.Fatal(name, i, v)
			}
			if name == "reject" && i == 3 && v.Events[4].Type != "run.rejected" {
				t.Fatal(v)
			}
			for range 2 {
				e, err = Open(root)
				if err != nil {
					t.Fatal(err)
				}
				tail, _, err := e.Snapshot(id, len(v.Events))
				if err != nil || len(tail.Events) != 0 || tail.Status != want {
					t.Fatal(tail, err)
				}
			}
			got, err := root.ReadFile(dir + "/events.jsonl")
			if err != nil || !bytes.HasPrefix(got, prefix) {
				t.Fatal("legacy prefix changed", err)
			}
		}
	}
}

func TestCommittedButUnpublished(t *testing.T) {
	root, e := setup(t)
	v, err := e.Start(policy.Operator, Start{"route", []byte(`{"priority":"high"}`), "first"})
	if err != nil {
		t.Fatal(err)
	}
	r := e.lookup(v.ID)
	decision := r.decision(r.tasks[0], policy.Operator, "yes", "approve")
	if _, err := store.Append(root, r.ID, v.Events, "task.transition", decision); err != nil {
		t.Fatal(err)
	}
	e, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	tail, _, err := e.Snapshot(v.ID, 3)
	if err != nil || tail.Status != "completed" || len(tail.Events) != 2 {
		t.Fatal(tail, err)
	}
	if _, err := store.Append(root, v.ID, snapshotEvents(t, e, v.ID), "task.transition", decision); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(root); err == nil {
		t.Fatal("accepted another decision after completion")
	}
}

func TestAppendFaultStopsRun(t *testing.T) {
	root, e := setup(t)
	v, err := e.Start(policy.Operator, Start{"route", []byte(`{"priority":"high"}`), "first"})
	if err != nil {
		t.Fatal(err)
	}
	path := "runs/" + v.ID + "/events.jsonl"
	if err := root.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	d := Decision{v.ID, "review", 3, "approve", "yes"}
	if _, err := e.Decide(policy.Operator, v.ID, d); err == nil {
		t.Fatal("missing write error")
	}
	if err := root.Rename(path+".saved", path); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Decide(policy.Operator, v.ID, d); err == nil {
		t.Fatal("retried uncertain append")
	}
	tail, _, err := e.Snapshot(v.ID, 3)
	if err == nil || len(tail.Events) != 0 || tail.Status != "pending" {
		t.Fatal(tail, err)
	}
	page, changed, err := e.Page(v.ID, 0, 2)
	if err == nil || changed == nil || page.Status != "pending" || page.LastSeq != 3 || len(page.Events) != 2 || page.Events[1].Hash != v.Events[1].Hash {
		t.Fatal("append fault hid or advanced the committed prefix", page.LastSeq, err)
	}
}
