// Package store persists one chain per run. The engine serializes writers.
package store

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"syscall"

	"tuktuk/internal/home"
)

const maxRecord = 2 << 20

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
		return strings.Repeat("0", 64)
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
	if !runID.MatchString(id) || kind == "" {
		return Event{}, fs.ErrInvalid
	}
	raw, err := json.Marshal(payload, json.Deterministic(true))
	if err != nil {
		return Event{}, err
	}
	e := Event{len(events) + 1, kind, raw, previous(events), ""}
	if e.Payload.Kind() != '{' {
		return Event{}, fs.ErrInvalid
	}
	e.Hash, err = e.hash()
	if err != nil {
		return Event{}, err
	}
	line, err := json.Marshal(e)
	if err != nil {
		return Event{}, err
	}
	if len(line) >= maxRecord {
		return Event{}, errors.New("event too large")
	}
	dir := "runs/" + id
	flags := os.O_WRONLY | os.O_APPEND | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if len(events) == 0 {
		if err := home.Check(root, "runs"); err != nil {
			return Event{}, err
		}
		if err := root.Mkdir(dir, 0700); err != nil {
			return Event{}, err
		}
		flags |= os.O_CREATE | os.O_EXCL
	} else if err := home.Check(root, dir+"/events.jsonl"); err != nil {
		return Event{}, err
	}
	f, err := root.OpenFile(dir+"/events.jsonl", flags, 0600)
	if err != nil {
		return Event{}, err
	}
	defer f.Close()
	if err := regular(f); err != nil {
		return Event{}, err
	}
	line = append(line, '\n')
	n, err := write(f, line)
	if err != nil {
		return Event{}, err
	}
	if n != len(line) {
		return Event{}, io.ErrShortWrite
	}
	if err := sync(f); err != nil {
		return Event{}, err
	}
	if len(events) == 0 {
		for _, path := range []string{dir, "runs", "."} {
			if err := syncDir(root, path, sync); err != nil {
				return Event{}, err
			}
		}
	}
	return e, nil
}

func syncDir(root *os.Root, path string, sync func(*os.File) error) error {
	d, err := root.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return sync(d)
}

func regular(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errors.New("unsafe journal file")
	}
	return nil
}

func Load(root *os.Root) (map[string][]Event, error) {
	if err := home.Dir(root, "runs"); err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(root.FS(), "runs")
	if err != nil {
		return nil, err
	}
	logs := make(map[string][]Event, len(entries))
	for _, entry := range entries {
		id := entry.Name()
		if !entry.IsDir() || !runID.MatchString(id) {
			return nil, errors.New("unexpected entry in runs")
		}
		events, err := read(root, "runs/"+id+"/events.jsonl")
		if err != nil {
			return nil, fmt.Errorf("run %s: %w", id, err)
		}
		if len(events) > 0 {
			if err := syncDir(root, "runs/"+id, (*os.File).Sync); err != nil {
				return nil, fmt.Errorf("run %s: %w", id, err)
			}
			logs[id] = events
		}
	}
	if len(logs) > 0 {
		for _, path := range []string{"runs", "."} {
			if err := syncDir(root, path, (*os.File).Sync); err != nil {
				return nil, err
			}
		}
	}
	return logs, nil
}

func read(root *os.Root, path string) ([]Event, error) {
	if err := home.Check(root, path); err != nil {
		// A crash between mkdir and the first append can leave an empty directory.
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	f, err := root.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := regular(f); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(f)
	var offset int64
	var events []Event
	for {
		var line []byte
		for {
			fragment, err := reader.ReadSlice('\n')
			if len(line)+len(fragment) > maxRecord {
				return nil, errors.New("oversized journal record")
			}
			if err == nil && len(line) == 0 {
				line = fragment
			} else {
				line = append(line, fragment...)
			}
			if err == bufio.ErrBufferFull {
				continue
			}
			if err == io.EOF {
				if len(line) > 0 {
					if err := f.Truncate(offset); err != nil {
						return nil, err
					}
				}
				// A complete final record may have survived a failed sync.
				// Make the recovered prefix durable before returning it.
				if offset > 0 || len(line) > 0 {
					if err := f.Sync(); err != nil {
						return nil, err
					}
				}
				return events, nil
			}
			if err != nil {
				return nil, err
			}
			break
		}
		var e Event
		if err := json.Unmarshal(line, &e, json.RejectUnknownMembers(true)); err != nil {
			return nil, err
		}
		hash, err := e.hash()
		if err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(e)
		if err != nil || !bytes.Equal(encoded, line[:len(line)-1]) || e.Seq != len(events)+1 || e.Type == "" || e.Payload.Kind() != '{' || e.PrevHash != previous(events) || e.Hash != hash {
			return nil, fmt.Errorf("invalid record %d", len(events)+1)
		}
		events = append(events, e)
		offset += int64(len(line))
	}
}
