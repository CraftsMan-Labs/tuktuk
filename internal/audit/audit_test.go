package audit

import (
	"bytes"
	"fmt"
	"os"
	"sync"
	"testing"
)

func TestCheckpointAfterConcurrentRecordingAndReopen(t *testing.T) {
	root := testRoot(t)
	log := openLog(t, root)
	record(t, log, "model.login", 0)
	initial, err := log.Checkpoint()
	if err != nil {
		t.Fatal(err)
	}
	const count = 16
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			id := fmt.Sprintf("%032x", i)
			for _, status := range []int{0, 403} {
				if err := log.RecordAction("restricted", "model.login", status, id); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	log = openLog(t, root)
	record(t, log, "run.cancel", 204)
	current, err := Head(root)
	if err != nil {
		t.Fatal(err)
	}
	if current.Seq != 2*count+2 || current.Hash == initial.Hash {
		t.Fatalf("unexpected current checkpoint: %+v", current)
	}
	data := readFile(t, root, logName)
	for i := range count {
		if bytes.Count(data, fmt.Appendf(nil, `"correlationId":"%032x"`, i)) != 2 {
			t.Fatalf("intent and outcome did not preserve request ID %032x", i)
		}
	}
	if err := Verify(root, initial); err != nil {
		t.Fatalf("initial checkpoint is no longer an ancestor: %v", err)
	}
	if err := Verify(root, current); err != nil {
		t.Fatal(err)
	}
}

func TestOpenRejectsAuditDamage(t *testing.T) {
	for _, name := range []string{"metadata mutation", "correlation mutation", "deleted middle record", "truncated tail", "missing newline", "uncommitted tail", "missing log", "missing head", "invalid head"} {
		t.Run(name, func(t *testing.T) {
			root := testRoot(t)
			log := openLog(t, root)
			const id = "0123456789abcdef0123456789abcdef"
			if err := log.RecordAction("restricted", "model.login", 403, id); err != nil {
				t.Fatal(err)
			}
			oldHead := readFile(t, root, headName)
			record(t, log, "model.logout", 204)
			record(t, log, "run.cancel", 204)
			data := readFile(t, root, logName)
			lines := bytes.SplitAfter(data, []byte{'\n'})
			switch name {
			case "metadata mutation":
				replaceFile(t, root, logName, bytes.Replace(data, []byte(`"status":403`), []byte(`"status":401`), 1))
			case "correlation mutation":
				replaceFile(t, root, logName, bytes.Replace(data, []byte(`"correlationId":"`+id), []byte(`"correlationId":"f123456789abcdef0123456789abcdef`), 1))
			case "deleted middle record":
				replaceFile(t, root, logName, bytes.Join([][]byte{lines[0], lines[2]}, nil))
			case "truncated tail":
				replaceFile(t, root, logName, bytes.Join(lines[:2], nil))
			case "missing newline":
				replaceFile(t, root, logName, data[:len(data)-1])
			case "uncommitted tail":
				replaceFile(t, root, headName, oldHead)
			case "missing log":
				removeFile(t, root, logName)
			case "missing head":
				removeFile(t, root, headName)
			case "invalid head":
				replaceFile(t, root, headName, []byte(`{"seq":3,"hash":"not-a-digest"}`))
			}
			if _, err := Open(root); err == nil {
				t.Fatal("opened a damaged audit log")
			}
		})
	}
}

func TestExternalCheckpointRejectsRollbackAndReplacement(t *testing.T) {
	root := testRoot(t)
	log := openLog(t, root)
	record(t, log, "run.start", 202)
	oldLog, oldHead := readFile(t, root, logName), readFile(t, root, headName)
	record(t, log, "run.cancel", 204)
	checkpoint, err := Head(root)
	if err != nil {
		t.Fatal(err)
	}

	replaceFile(t, root, logName, oldLog)
	replaceFile(t, root, headName, oldHead)
	openLog(t, root) // The pair is locally consistent but stale.
	if err := Verify(root, checkpoint); err == nil {
		t.Fatal("external checkpoint accepted a rollback")
	}

	removeFile(t, root, logName)
	removeFile(t, root, headName)
	if err := Verify(root, checkpoint); err == nil {
		t.Fatal("external checkpoint accepted deleted state")
	}
	if _, err := Head(root); err == nil {
		t.Fatal("returned a checkpoint for deleted state")
	}
	for _, name := range []string{logName, headName} {
		if _, err := root.Lstat(name); !os.IsNotExist(err) {
			t.Fatalf("verification changed %s: %v", name, err)
		}
	}

	log = openLog(t, root)
	record(t, log, "model.login", 403)
	record(t, log, "model.logout", 204)
	openLog(t, root) // A different history at the same sequence is also consistent.
	if err := Verify(root, checkpoint); err == nil {
		t.Fatal("external checkpoint accepted a replacement history")
	}
}

func TestAuditFilesMustRemainPrivate(t *testing.T) {
	for _, file := range []string{logName, headName} {
		t.Run(file, func(t *testing.T) {
			root := testRoot(t)
			log := openLog(t, root)
			record(t, log, "run.start", 202)
			info, err := root.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode() != 0600 {
				t.Fatalf("new %s mode is %v", file, info.Mode())
			}
			if err := root.Chmod(file, 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(root); err == nil {
				t.Fatal("opened publicly readable audit state")
			}
			if err := root.Chmod(file, 0600); err != nil {
				t.Fatal(err)
			}
			if err := root.Rename(file, "private-target"); err != nil {
				t.Fatal(err)
			}
			if err := root.Symlink("private-target", file); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(root); err == nil {
				t.Fatal("followed a symlink to audit state")
			}
		})
	}
}

func TestRecordRejectsLiveTruncationWithoutMovingHead(t *testing.T) {
	root := testRoot(t)
	log := openLog(t, root)
	record(t, log, "run.start", 202)
	data, head := readFile(t, root, logName), readFile(t, root, headName)
	replaceFile(t, root, logName, nil)
	if err := log.Record("restricted", "run.cancel", 204); err == nil {
		t.Fatal("appended after live truncation")
	}
	if !bytes.Equal(head, readFile(t, root, headName)) || len(readFile(t, root, logName)) != 0 {
		t.Fatal("failed record modified audit state")
	}
	replaceFile(t, root, logName, data)
	if err := log.Record("restricted", "run.cancel", 204); err == nil {
		t.Fatal("resumed writes without reopening and verifying")
	}
	record(t, openLog(t, root), "run.cancel", 204)
}

func TestRecordDoesNotPersistInvalidMetadata(t *testing.T) {
	root := testRoot(t)
	log := openLog(t, root)
	record(t, log, "run.start", 0)
	before, err := Head(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []struct {
		profile string
		action  string
		status  int
	}{
		{"user-provided", "run.start", 200},
		{"restricted", "/api/runs/user-provided", 200},
		{"restricted", "run.start", -1},
	} {
		if err := log.Record(input.profile, input.action, input.status); err == nil {
			t.Fatalf("accepted invalid metadata: %+v", input)
		}
	}
	for _, id := range []string{"", "0123456789abcdef", "0123456789ABCDEF0123456789ABCDEF"} {
		if err := log.RecordAction("restricted", "run.start", 0, id); err == nil {
			t.Fatalf("accepted invalid correlation ID: %q", id)
		}
	}
	after, err := Head(root)
	if err != nil || after != before {
		t.Fatalf("invalid metadata changed head: %+v, %v", after, err)
	}
}

func testRoot(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func openLog(t *testing.T, root *os.Root) *Log {
	t.Helper()
	log, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	return log
}

func record(t *testing.T, log *Log, action string, status int) {
	t.Helper()
	if err := log.Record("restricted", action, status); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, root *os.Root, name string) []byte {
	t.Helper()
	data, err := root.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func replaceFile(t *testing.T, root *os.Root, name string, data []byte) {
	t.Helper()
	if err := root.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func removeFile(t *testing.T, root *os.Root, name string) {
	t.Helper()
	if err := root.Remove(name); err != nil {
		t.Fatal(err)
	}
}
