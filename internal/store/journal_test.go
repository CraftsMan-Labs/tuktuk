package store

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"tuktuk/internal/home"
)

func TestJournal(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := Load(root); err != nil {
		t.Fatal(err)
	}
	id := home.Token(16)
	path := "runs/" + id + "/events.jsonl"
	created, err := Append(root, id, nil, "run.created", struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	const valueStart, valueEnd = `{"data":"`, `"}`
	value := valueStart + strings.Repeat("x", (64<<10)-len(valueStart)-len(valueEnd)) + valueEnd
	const checkpoint = `{"state":"pending","stepId":"await-signal","phase":"execute"}`
	receipt := jsontext.Value(`{"version":1,"taskId":"` + id + `","kind":"signal.received",` +
		`"from":` + checkpoint + `,"to":` + checkpoint + `,"signal":{"name":"ready","key":"case-1","version":1,` +
		`"value":` + value + `,"actor":"local","commandId":"deliver-1","receivedAt":"2026-01-01T00:00:00Z"}}`)
	received, err := Append(root, id, []Event{created}, "task.transition", receipt)
	if err != nil {
		t.Fatal(err)
	}
	original, err := root.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// End midway through a large record, after several reader buffers.
	torn := bytes.Join([][]byte{original, []byte(`{"seq":3,"type":"task.transition","payload":`), receipt[:len(receipt)/2]}, nil)
	if err := root.WriteFile(path, torn, 0600); err != nil {
		t.Fatal(err)
	}
	logs, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	events := logs[id]
	if len(events) != 2 || events[1].Hash != received.Hash || !bytes.Equal(events[1].Payload, receipt) {
		t.Fatal("64 KiB receipt did not survive torn-tail repair")
	}
	data, err := root.ReadFile(path)
	if err != nil || !bytes.Equal(data, original) {
		t.Fatal("tail not removed", err)
	}
	consumption := jsontext.Value(`{"version":1,"taskId":"` + id + `","kind":"signal.consumed",` +
		`"from":` + checkpoint + `,"to":{"state":"pending","stepId":"end","phase":"execute"},"receiptSeq":2}`)
	consumed, err := Append(root, id, events, "task.transition", consumption)
	if err != nil {
		t.Fatal(err)
	}
	logs, err = Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if replay := logs[id]; len(replay) != 3 || replay[1].Hash != received.Hash || replay[2].Hash != consumed.Hash || replay[2].PrevHash != received.Hash {
		t.Fatal("append after repair did not extend the recovered chain")
	}
	complete, err := root.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	badChain := func(change func(*Event)) []byte {
		e := Event{Seq: consumed.Seq + 1, Type: "task.transition", Payload: jsontext.Value(`{}`), PrevHash: consumed.Hash}
		change(&e)
		e.Hash, err = e.hash()
		if err != nil {
			t.Fatal(err)
		}
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Join([][]byte{complete, line, {'\n'}}, nil)
	}
	for name, bad := range map[string][]byte{
		"middle stale hash": bytes.Replace(complete, []byte("signal.received"), []byte("signal.corrupted"), 1),
		"empty object":      append(bytes.Clone(complete), "{}\n"...),
		"invalid JSON":      append(bytes.Clone(complete), "{\n"...),
		"wrong link":        badChain(func(e *Event) { e.PrevHash = received.Hash }),
		"wrong sequence":    badChain(func(e *Event) { e.Seq++ }),
	} {
		t.Run(name, func(t *testing.T) {
			if err := root.WriteFile(path, bad, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(root); err == nil {
				t.Error("corruption ignored")
			}
			data, err := root.ReadFile(path)
			if err != nil || !bytes.Equal(data, bad) {
				t.Fatal("complete corruption was modified", err)
			}
		})
	}
	if err := root.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("events.jsonl.saved", path); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root); err == nil {
		t.Error("read through symlink")
	}
	if _, err := Append(root, id, events, "extra", struct{}{}); err == nil {
		t.Error("wrote through symlink")
	}
	if err := root.Rename("runs", "archive"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("archive", root.Name()+"/runs"); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root); err == nil {
		t.Error("linked runs directory")
	}
}

func TestAppendRecovery(t *testing.T) {
	interrupted := errors.New("interrupted append")
	writePartial := func(writeErr error) func(*os.File, []byte) (int, error) {
		return func(f *os.File, line []byte) (int, error) {
			n, err := f.Write(line[:len(line)/2])
			if err != nil {
				return n, err
			}
			return n, writeErr
		}
	}
	for _, tt := range []struct {
		name     string
		write    func(*os.File, []byte) (int, error)
		sync     func(*os.File) error
		wantErr  error
		complete bool
	}{
		{"before write", func(*os.File, []byte) (int, error) { return 0, interrupted }, (*os.File).Sync, interrupted, false},
		{"mid-record", writePartial(interrupted), (*os.File).Sync, interrupted, false},
		{"short write", writePartial(nil), (*os.File).Sync, io.ErrShortWrite, false},
		{"sync failure", (*os.File).Write, func(*os.File) error { return interrupted }, interrupted, true},
		{"after sync before publication", (*os.File).Write, (*os.File).Sync, nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root, err := home.Open(t.TempDir() + "/state")
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if _, err := Load(root); err != nil {
				t.Fatal(err)
			}
			const id = "0123456789abcdef0123456789abcdef"
			path := "runs/" + id + "/events.jsonl"
			created, err := Append(root, id, nil, "run.created", struct{}{})
			if err != nil {
				t.Fatal(err)
			}
			prefix, err := root.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			payload := jsontext.Value(`{"version":1,"taskId":"` + id + `","kind":"completed","from":{"state":"pending","stepId":"end","phase":"execute"},"to":{"state":"completed","stepId":"end","phase":"done"}}`)
			const kind = "task.transition"
			e, err := appendEvent(root, id, []Event{created}, kind, payload, tt.write, tt.sync)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("append error = %v, want %v", err, tt.wantErr)
			}
			if err != nil && (e.Seq != 0 || e.Hash != "" || len(e.Payload) != 0) {
				t.Fatalf("append published a failed write: %+v", e)
			}
			wantData := prefix
			wantCount := 1
			if tt.complete {
				wantData, err = root.ReadFile(path)
				if err != nil || !bytes.HasPrefix(wantData, prefix) {
					t.Fatal("transition changed committed prefix", err)
				}
				wantCount++
			}
			for range 2 {
				logs, err := Load(root)
				if err != nil {
					t.Fatal(err)
				}
				events := logs[id]
				if len(events) != wantCount || events[0].Hash != created.Hash {
					t.Fatalf("recovered %d events, want %d with an unchanged prefix", len(events), wantCount)
				}
				if tt.complete {
					last := events[1]
					if last.Seq != 2 || last.PrevHash != created.Hash || last.Type != kind || !bytes.Equal(last.Payload, payload) {
						t.Fatalf("recovered a different transition: %+v", last)
					}
				}
				data, err := root.ReadFile(path)
				if err != nil || !bytes.Equal(data, wantData) {
					t.Fatal("recovery changed committed bytes or kept a partial record", err)
				}
			}
		})
	}
}

func TestIndexedJournalReadsCommittedPrefix(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := home.Dir(root, "runs"); err != nil {
		t.Fatal(err)
	}
	const id = "0123456789abcdef0123456789abcdef"
	const path = "runs/" + id + "/events.jsonl"
	var j Journal
	first, err := j.Append(root, id, "run.created", struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	prefix := j
	payload := jsontext.Value(`{"body":"` + strings.Repeat("v", 64<<10) + `"}`)
	second, err := j.Append(root, id, "task.transition", payload)
	if err != nil {
		t.Fatal(err)
	}
	f, err := root.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(`{"seq":3`)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	if _, err := j.Append(root, id, "task.transition", struct{}{}); err == nil {
		t.Fatal("indexed append wrote after a tail requiring recovery")
	}
	old, err := prefix.Read(root, id, 0, 1)
	if err != nil || len(old) != 1 || old[0].Hash != first.Hash {
		t.Fatal("append changed a captured prefix", err)
	}
	page, err := j.Read(root, id, 1, j.Len())
	if err != nil || len(page) != 1 || page[0].Hash != second.Hash || !bytes.Equal(page[0].Payload, payload) {
		t.Fatal("indexed read missed the last committed record", err)
	}
	if actual, err := root.ReadFile(path); err != nil || !bytes.HasSuffix(actual, []byte(`{"seq":3`)) {
		t.Fatal("append or read modified the tail", err)
	}
}
