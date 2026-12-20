package store

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"

	"tuktuk/internal/home"
)

type record struct {
	end    int64
	digest [sha256.Size]byte
}

// Journal indexes committed records without keeping their payloads. Its owner
// serializes appends and copies the index under that lock for independent reads.
// An append never modifies any record in a previously copied prefix.
type Journal struct {
	records []record
	last    string
	archive *archiveIndex
	quota   *Quota
}

func (j Journal) Len() int { return len(j.records) }

func (j Journal) Compacted() bool { return j.archive != nil }

// DiskBytes counts the physical, committed journal bytes, not the expanded
// size of an archive. Use it after recovery has removed any torn live tail.
func (j Journal) DiskBytes() int64 {
	if j.archive != nil {
		return j.archive.size + int64(len(legacyGuard))
	}
	return j.offset(j.Len())
}

func (j *Journal) SetQuota(q *Quota) { j.quota = q }

func (j Journal) offset(seq int) int64 {
	if seq == 0 {
		return 0
	}
	return j.records[seq-1].end
}

func (j Journal) previous() string {
	if j.last == "" {
		return zeroHash
	}
	return j.last
}

// Append writes and syncs the new event before extending the index. A failed
// append leaves the committed prefix readable but requires recovery to resume.
func (j *Journal) Append(root *os.Root, id, kind string, payload any) (Event, error) {
	if j.Compacted() {
		return Event{}, errors.New("cannot append to compacted journal")
	}
	event, rec, err := appendReserved(j.quota, root, id, j.Len()+1, j.previous(), j.offset(j.Len()), kind, payload, (*os.File).Write, (*os.File).Sync)
	if err != nil {
		return Event{}, err
	}
	j.records = append(j.records, rec)
	j.last = event.Hash
	return event, nil
}

// Recover validates and replays journals one record at a time. During the
// callback, the index for that run contains only the records before event.
// Callers must not publish results or dispatch work before Recover succeeds.
func Recover(root *os.Root, replay func(id string, journal *Journal, event Event) error) error {
	return recoverAll(root, true, replay)
}

// Inspect replays without changes or repair. Maintenance must not rewrite
// unrelated journals while determining which runs it can operate on.
func Inspect(root *os.Root, replay func(id string, journal *Journal, event Event) error) error {
	return recoverAll(root, false, replay)
}

func recoverAll(root *os.Root, repair bool, replay func(string, *Journal, Event) error) error {
	if repair {
		if err := home.Dir(root, "runs"); err != nil {
			return err
		}
	} else if err := home.Check(root, "runs"); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	entries, err := fs.ReadDir(root.FS(), "runs")
	if err != nil {
		return err
	}
	recovered := false
	for _, entry := range entries {
		id := entry.Name()
		if !entry.IsDir() || !runID.MatchString(id) {
			return errors.New("unexpected entry in runs")
		}
		j := new(Journal)
		if err := j.recover(root, id, repair, replay); err != nil {
			return fmt.Errorf("run %s: %w", id, err)
		}
		if repair && j.Len() > 0 {
			if err := syncDir(root, "runs/"+id, (*os.File).Sync); err != nil {
				return fmt.Errorf("run %s: %w", id, err)
			}
			recovered = true
		}
	}
	if recovered {
		for _, path := range []string{"runs", "."} {
			if err := syncDir(root, path, (*os.File).Sync); err != nil {
				return err
			}
		}
	}
	return nil
}

func (j *Journal) recover(root *os.Root, id string, repair bool, replay func(string, *Journal, Event) error) error {
	path := journalPath(id)
	archive := archivePath(id)
	if _, err := root.Lstat(archive); err == nil {
		if err := checkGuard(root, path); err != nil {
			return fmt.Errorf("archive downgrade guard: %w", err)
		}
		f, err := openArchive(root, archive)
		if err != nil {
			return err
		}
		defer f.Close()
		return j.recoverArchive(f, id, replay)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := home.Check(root, path); err != nil {
		// A crash between mkdir and the first append can leave an empty directory.
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	flags := os.O_RDONLY
	if repair {
		flags = os.O_RDWR
	}
	f, err := openJournal(root, path, flags)
	if err != nil {
		return err
	}
	defer f.Close()
	torn, err := j.recoverRecords(f, id, replay)
	if err != nil {
		return err
	}
	if !repair {
		if torn {
			return errors.New("torn journal tail; recover the home before maintenance")
		}
		return nil
	}
	offset := j.offset(j.Len())
	if torn {
		if err := f.Truncate(offset); err != nil {
			return err
		}
	}
	// A complete final record may have survived a failed sync.
	if offset > 0 || torn {
		return f.Sync()
	}
	return nil
}

func (j *Journal) recoverRecords(r io.Reader, id string, replay func(string, *Journal, Event) error) (torn bool, err error) {
	reader := bufio.NewReader(r)
	var scratch []byte
	offset := j.offset(j.Len())
	for {
		line, err := recordLine(reader, &scratch)
		if err == io.EOF {
			return len(line) > 0, nil
		}
		if err != nil {
			return false, err
		}
		event, err := decode(line)
		if err != nil {
			return false, err
		}
		hash, err := event.hash()
		if err != nil {
			return false, err
		}
		encoded, err := json.Marshal(event)
		if err != nil || !bytes.Equal(encoded, line[:len(line)-1]) || event.Seq != j.Len()+1 || event.Type == "" || event.Payload.Kind() != '{' || event.PrevHash != j.previous() || event.Hash != hash {
			return false, fmt.Errorf("invalid record %d", j.Len()+1)
		}
		if err := replay(id, j, event); err != nil {
			return false, err
		}
		offset += int64(len(line))
		j.records = append(j.records, record{offset, sha256.Sum256(line)})
		j.last = event.Hash
	}
}

// Read returns independent copies of (after, end] from this committed index.
// Reads seek directly to the live record or its archived block.
func (j Journal) Read(root *os.Root, id string, after, end int) ([]Event, error) {
	if !runID.MatchString(id) || after < 0 || end < after || end > j.Len() {
		return nil, fs.ErrInvalid
	}
	if after == end {
		return []Event{}, nil
	}
	path := journalPath(id)
	var f *os.File
	var err error
	if j.archive == nil {
		if err := home.Check(root, path); err != nil {
			return nil, err
		}
		f, err = openJournal(root, path, os.O_RDONLY)
	} else {
		f, err = openArchive(root, archivePath(id))
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	stream, err := j.rawReader(f, j.offset(after), j.offset(end))
	if err != nil {
		return nil, err
	}
	reader := bufio.NewReader(stream)
	var scratch []byte
	events := make([]Event, end-after)
	for i := range events {
		line, err := recordLine(reader, &scratch)
		if err == io.EOF {
			return nil, io.ErrUnexpectedEOF
		}
		if err != nil {
			return nil, err
		}
		// Recovery and append pinned these exact bytes, so we need not
		// reconstruct the chain or marshal a canonical record on each read.
		if sha256.Sum256(line) != j.records[after+i].digest {
			return nil, fmt.Errorf("invalid record %d", after+i+1)
		}
		events[i], err = decode(line)
		if err != nil {
			return nil, err
		}
	}
	return events, nil
}

func openJournal(root *os.Root, path string, flags int) (*os.File, error) {
	f, err := root.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if err := regular(f, -1); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func decode(line []byte) (Event, error) {
	var event Event
	err := json.Unmarshal(line, &event, json.RejectUnknownMembers(true))
	return event, err
}

// recordLine borrows the reader buffer for short lines, growing reusable
// scratch only for records that span buffers. EOF can include a torn record.
func recordLine(reader *bufio.Reader, scratch *[]byte) ([]byte, error) {
	fragment, err := reader.ReadSlice('\n')
	if err != bufio.ErrBufferFull {
		return fragment, err
	}
	*scratch = append((*scratch)[:0], fragment...)
	for err == bufio.ErrBufferFull {
		fragment, err = reader.ReadSlice('\n')
		if len(*scratch)+len(fragment) > maxRecord {
			return nil, errors.New("oversized journal record")
		}
		*scratch = append(*scratch, fragment...)
	}
	return *scratch, err
}
