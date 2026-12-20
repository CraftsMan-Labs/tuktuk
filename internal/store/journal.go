// Package store persists one chain per run. The engine serializes writers.
package store

import (
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"syscall"

	"tuktuk/internal/home"
)

const (
	maxRecord = 2 << 20
	zeroHash  = "0000000000000000000000000000000000000000000000000000000000000000"
)

var runID = regexp.MustCompile(`^[0-9a-f]{32}$`)

type Event struct {
	Seq      int            `json:"seq"`
	Type     string         `json:"type"`
	Payload  jsontext.Value `json:"payload"`
	PrevHash string         `json:"prevHash"`
	Hash     string         `json:"hash,omitempty"`
}

func previous(events []Event) string {
	if len(events) == 0 {
		return zeroHash
	}
	return events[len(events)-1].Hash
}

func (e Event) hash() (string, error) {
	e.Hash = ""
	b, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}

// Append returns an event only after it is durable. An error can leave bytes on
// disk; callers must recover the journal before resuming writes to that run.
func Append(root *os.Root, id string, events []Event, kind string, payload any) (Event, error) {
	return appendEvent(root, id, events, kind, payload, (*os.File).Write, (*os.File).Sync)
}

func appendEvent(root *os.Root, id string, events []Event, kind string, payload any, write func(*os.File, []byte) (int, error), sync func(*os.File) error) (Event, error) {
	e, _, err := appendReserved(nil, root, id, len(events)+1, previous(events), -1, kind, payload, write, sync)
	return e, err
}

func appendReserved(q *Quota, root *os.Root, id string, seq int, prev string, offset int64, kind string, payload any, write func(*os.File, []byte) (int, error), sync func(*os.File) error) (Event, record, error) {
	if !runID.MatchString(id) || kind == "" {
		return Event{}, record{}, fs.ErrInvalid
	}
	raw, err := json.Marshal(payload, json.Deterministic(true))
	if err != nil {
		return Event{}, record{}, err
	}
	e := Event{seq, kind, raw, prev, ""}
	if e.Payload.Kind() != '{' {
		return Event{}, record{}, fs.ErrInvalid
	}
	e.Hash, err = e.hash()
	if err != nil {
		return Event{}, record{}, err
	}
	line, err := json.Marshal(e)
	if err != nil {
		return Event{}, record{}, err
	}
	if len(line) >= maxRecord {
		return Event{}, record{}, errors.New("event too large")
	}
	line = append(line, '\n')
	// A failed write or sync can leave the entire line on disk. Keep its
	// reservation until recovery can measure the committed prefix.
	if err := q.Reserve(int64(len(line))); err != nil {
		return Event{}, record{}, err
	}
	if err := writeRecord(root, id, seq == 1, offset, line, write, sync); err != nil {
		return Event{}, record{}, err
	}
	return e, record{offset + int64(len(line)), sha256.Sum256(line)}, nil
}

func writeRecord(root *os.Root, id string, first bool, offset int64, line []byte, write func(*os.File, []byte) (int, error), sync func(*os.File) error) error {
	dir := "runs/" + id
	path := dir + "/events.jsonl"
	flags := os.O_WRONLY | os.O_APPEND | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if first {
		if err := home.Check(root, "runs"); err != nil {
			return err
		}
		if err := root.Mkdir(dir, 0700); err != nil {
			return err
		}
		flags |= os.O_CREATE | os.O_EXCL
	} else if err := home.Check(root, path); err != nil {
		return err
	}
	f, err := root.OpenFile(path, flags, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := regular(f, offset); err != nil {
		return err
	}
	n, err := write(f, line)
	if err != nil {
		return err
	}
	if n != len(line) {
		return io.ErrShortWrite
	}
	if err := sync(f); err != nil {
		return err
	}
	if first {
		for _, path := range []string{dir, "runs", "."} {
			if err := syncDir(root, path, sync); err != nil {
				return err
			}
		}
	}
	return nil
}

func syncDir(root *os.Root, path string, sync func(*os.File) error) error {
	d, err := root.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return sync(d)
}

func regular(f *os.File, size int64) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errors.New("unsafe journal file")
	}
	if size >= 0 && info.Size() != size {
		return errors.New("journal size differs from committed history")
	}
	return nil
}

// Load materializes journals for callers that need full copies. The engine
// instead streams each record through Recover.
func Load(root *os.Root) (map[string][]Event, error) {
	logs := make(map[string][]Event)
	err := Recover(root, func(id string, _ *Journal, event Event) error {
		logs[id] = append(logs[id], event)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return logs, nil
}
