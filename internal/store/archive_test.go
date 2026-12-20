package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"tuktuk/internal/home"
)

const archiveTestRun = "0123456789abcdef0123456789abcdef"

func archiveTestHome(t *testing.T) *os.Root {
	t.Helper()
	root, err := home.Open(t.TempDir() + "/home")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func archiveTestJournal(t *testing.T, root *os.Root, text string, count int) (Journal, []Event) {
	t.Helper()
	if err := home.Dir(root, "runs"); err != nil {
		t.Fatal(err)
	}
	var j Journal
	var events []Event
	for range count {
		event, err := j.Append(root, archiveTestRun, "test.record", map[string]string{"body": text})
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	return j, events
}

func TestArchiveIndexedReadAndStrictRecovery(t *testing.T) {
	root := archiveTestHome(t)
	j, want := archiveTestJournal(t, root, strings.Repeat("x", 1<<20), 2)
	changed, err := j.Compact(root, archiveTestRun, time.Now().Add(time.Hour))
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	var recovered *Journal
	replay := func(_ string, history *Journal, _ Event) error {
		recovered = history
		return nil
	}
	if err := Recover(root, replay); err != nil {
		t.Fatal(err)
	}
	got, err := recovered.Read(root, archiveTestRun, 0, 2)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("archived journal did not reproduce the records", err)
	}
	archive, err := root.Stat(archivePath(archiveTestRun))
	if err != nil {
		t.Fatal(err)
	}
	guard, err := root.Stat(journalPath(archiveTestRun))
	if err != nil {
		t.Fatal(err)
	}
	if recovered.DiskBytes() != archive.Size()+guard.Size() || recovered.DiskBytes() >= j.DiskBytes() {
		t.Fatal("physical accounting must include the archive and guard, not the uncompressed history")
	}
	f, err := root.OpenFile(archivePath(archiveTestRun), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{0}, recovered.archive.blocks[0].offset); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	got, err = recovered.Read(root, archiveTestRun, 1, 2)
	if err != nil || !reflect.DeepEqual(got, want[1:]) {
		t.Fatal("reading a later block must not inflate preceding blocks", err)
	}
	if _, err := recovered.Read(root, archiveTestRun, 0, 1); err == nil {
		t.Fatal("read accepted corrupted block")
	}
	if err := Recover(root, replay); err == nil {
		t.Fatal("recovery accepted corrupted block")
	}
	if err := root.Remove(archivePath(archiveTestRun)); err != nil {
		t.Fatal(err)
	}
	if err := Recover(root, replay); err == nil {
		t.Fatal("sole downgrade guard was treated as an empty journal")
	}
}

func TestArchiveRejectsMalformedAndNeverOverwrites(t *testing.T) {
	origin := archiveTestHome(t)
	j, _ := archiveTestJournal(t, origin, strings.Repeat("private payload", 100), 1)
	if _, err := j.Compact(origin, archiveTestRun, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	valid, err := origin.ReadFile(archivePath(archiveTestRun))
	if err != nil {
		t.Fatal(err)
	}
	excess := bytes.Clone(valid)
	raw := binary.BigEndian.Uint32(excess[archiveHeader+4:]) - 1
	binary.BigEndian.PutUint64(excess[len(archiveMagic)+32:], uint64(raw))
	binary.BigEndian.PutUint32(excess[archiveHeader+4:], raw)
	trailing := append(bytes.Clone(valid), 0)
	binary.BigEndian.PutUint32(trailing[archiveHeader:], binary.BigEndian.Uint32(trailing[archiveHeader:])+1)
	metadata := bytes.Clone(valid)
	metadata[archiveHeader+blockHeader+4] = 1 // gzip modification times are not part of this format.
	replay := func(string, *Journal, Event) error { return nil }
	admit := func(string, int64) error { return nil }
	dest := archiveTestHome(t)
	for _, test := range []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"partial magic", valid[:1]},
		{"truncated member", valid[:len(valid)-1]},
		{"expansion exceeds declared length", excess},
		{"unconsumed member bytes", trailing},
		{"unexpected gzip metadata", metadata},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := RestoreArchive(dest, bytes.NewReader(test.data), sha256.Sum256(test.data), replay, admit); err == nil {
				t.Fatal("accepted malformed archive even with the matching transfer digest")
			}
			if _, err := dest.Lstat("runs/" + archiveTestRun); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("failed restore published a run directory", err)
			}
		})
	}
	if err := home.Dir(dest, "runs/"+archiveTestRun); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreArchive(dest, bytes.NewReader(valid), sha256.Sum256(valid), replay, admit); !errors.Is(err, fs.ErrExist) {
		t.Fatal("restoring must not replace even an empty run directory", err)
	}
	if _, err := dest.Lstat(archivePath(archiveTestRun)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("failed restore populated an unrelated directory", err)
	}
	if err := origin.WriteFile(archivePath(archiveTestRun), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Recover(origin, replay); err == nil {
		t.Fatal("recovery accepted an empty archive beside a valid guard")
	}
}

func TestArchiveCompactionPreservesUnexpectedFiles(t *testing.T) {
	root := archiveTestHome(t)
	j, _ := archiveTestJournal(t, root, "private", 1)
	path := "runs/" + archiveTestRun + "/unrelated"
	if err := root.WriteFile(path, []byte("do not replace"), 0600); err != nil {
		t.Fatal(err)
	}
	if changed, err := j.Compact(root, archiveTestRun, time.Now().Add(time.Hour)); changed || err == nil {
		t.Fatal("compaction replaced a directory containing unrelated data", err)
	}
	if data, err := root.ReadFile(path); err != nil || string(data) != "do not replace" {
		t.Fatal("unrelated data changed", err)
	}
	if _, err := j.Read(root, archiveTestRun, 0, 1); err != nil {
		t.Fatal("live journal was not preserved", err)
	}
}

func TestArchiveCompactionSkipsLargerRepresentation(t *testing.T) {
	root := archiveTestHome(t)
	j, want := archiveTestJournal(t, root, "", 1)
	if changed, err := j.Compact(root, archiveTestRun, time.Now().Add(time.Hour)); changed || err != nil {
		t.Fatal("compaction should skip an archive and guard larger than the live journal", changed, err)
	}
	if _, err := root.Lstat(archivePath(archiveTestRun)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("larger archive was published", err)
	}
	if got, err := j.Read(root, archiveTestRun, 0, 1); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("live journal changed", err)
	}
}

func TestArchiveRecoveryIgnoresInterruptedPublication(t *testing.T) {
	root := archiveTestHome(t)
	_, want := archiveTestJournal(t, root, "original", 1)
	_, stage, err := stageArchive(root)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := stage.WriteString(archiveMagic[:4])
	if err := errors.Join(writeErr, stage.Close()); err != nil {
		t.Fatal(err)
	}
	// A crash can leave a partial stage in the home, but never in runs/.
	got, err := Load(root)
	if err != nil || !reflect.DeepEqual(got[archiveTestRun], want) {
		t.Fatal("an abandoned stage interfered with the live run", err)
	}
}
