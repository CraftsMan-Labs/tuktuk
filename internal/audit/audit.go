// Package audit writes a durable, metadata-only audit chain.
package audit

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"sync"
	"syscall"
	"time"

	"tuktuk/internal/home"
)

const (
	logName          = "audit.jsonl"
	headName         = "audit-head.json"
	maxLine          = 1024
	policyVersion    = 1 // Bump when the audited deployment policy changes.
	correlationIDLen = 32
	zeroHash         = "0000000000000000000000000000000000000000000000000000000000000000"
)

var (
	actionLabel      = regexp.MustCompile(`^[a-z]+(\.[a-z]+)*$`)
	errUninitialized = errors.New("audit: log and head are missing")
)

// Checkpoint anchors the log through Seq. Preserve it separately from the
// audited home; the local head alone cannot authenticate a rewritten pair.
type Checkpoint struct {
	Seq  uint64 `json:"seq"`
	Hash string `json:"hash"`
}

type event struct {
	Seq           uint64    `json:"seq"`
	PolicyVersion int       `json:"policyVersion"`
	Time          time.Time `json:"time"`
	Profile       string    `json:"profile"`
	Action        string    `json:"action"`
	Status        int       `json:"status"`
	CorrelationID string    `json:"correlationId,omitempty"`
	PrevHash      string    `json:"prevHash"`
	Hash          string    `json:"hash,omitempty"`
}

type state struct {
	head Checkpoint
	size int64
}

// Log serializes calls from one writer. The caller must hold exclusive writer
// ownership of the home and keep the supplied root open while using the log.
// The log itself holds no open file descriptors.
type Log struct {
	mu     sync.Mutex
	root   *os.Root
	state  state
	failed error
}

// Open verifies existing files or initializes a new log if both are absent.
// It never repairs an incomplete or inconsistent log and head pair.
func Open(root *os.Root) (*Log, error) {
	s, err := load(root, nil)
	if err == errUninitialized {
		f, _, err := openPrivate(root, logName, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
		if err != nil {
			return nil, err
		}
		if err := syncClose(f, nil); err != nil {
			return nil, err
		}
		s.head.Hash = zeroHash
		if err := writeHead(root, s.head); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	return &Log{root: root, state: s}, nil
}

// Record commits fixed metadata only. Action must be a code-defined label,
// never a request path, identifier, or other user-provided string. Status 0
// signifies intent; otherwise status is an HTTP status code.
func (l *Log) Record(profile, action string, status int) error {
	return l.record(profile, action, status, "")
}

// RecordAction correlates events for one operation using an internally generated
// 128-bit ID encoded as lowercase hex. Never use an externally supplied ID.
func (l *Log) RecordAction(profile, action string, status int, id string) error {
	if !validHex(id, correlationIDLen) {
		return errors.New("audit: invalid correlation ID")
	}
	return l.record(profile, action, status, id)
}

func (l *Log) record(profile, action string, status int, id string) error {
	if !validMetadata(profile, action, status) {
		return errors.New("audit: invalid metadata")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed != nil {
		return l.failed
	}
	if err := l.appendEvent(profile, action, status, id); err != nil {
		l.failed = fmt.Errorf("audit: recording stopped: %w", err)
		return l.failed
	}
	return nil
}

func (l *Log) appendEvent(profile, action string, status int, id string) error {
	head, err := readHead(l.root)
	if err != nil {
		return err
	}
	if head != l.state.head {
		return errors.New("local head changed while recording")
	}
	e := event{
		Seq:           head.Seq + 1,
		PolicyVersion: policyVersion,
		Time:          time.Now().UTC(),
		Profile:       profile,
		Action:        action,
		Status:        status,
		CorrelationID: id,
		PrevHash:      head.Hash,
	}
	line, hash, err := encodeEvent(e)
	if err != nil {
		return err
	}
	f, info, err := openPrivate(l.root, logName, os.O_WRONLY|os.O_APPEND)
	if err != nil {
		return err
	}
	if info.Size() != l.state.size {
		f.Close()
		return errors.New("log size changed while recording")
	}
	_, err = f.Write(line)
	if err := syncClose(f, err); err != nil {
		return err
	}
	head = Checkpoint{Seq: e.Seq, Hash: hash}
	if err := writeHead(l.root, head); err != nil {
		return err
	}
	l.state = state{head: head, size: l.state.size + int64(len(line))}
	return nil
}

// Checkpoint returns the last committed event for export to independent storage.
// An empty log has no event to anchor.
func (l *Log) Checkpoint() (Checkpoint, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed != nil {
		return Checkpoint{}, l.failed
	}
	return exportCheckpoint(l.state.head)
}

// Head verifies a quiescent log and returns its current checkpoint without
// initializing or changing any files. An empty log has no event to anchor.
func Head(root *os.Root) (Checkpoint, error) {
	s, err := load(root, nil)
	if err != nil {
		return Checkpoint{}, err
	}
	return exportCheckpoint(s.head)
}

func exportCheckpoint(head Checkpoint) (Checkpoint, error) {
	if head.Seq == 0 {
		return Checkpoint{}, errors.New("audit: no events to checkpoint")
	}
	return head, nil
}

// Verify checks a quiescent log and local head against a previously trusted
// checkpoint. Later events are allowed, but only the prefix through the
// checkpoint is externally anchored. Verify never writes or initializes files.
func Verify(root *os.Root, checkpoint Checkpoint) error {
	if checkpoint.Seq == 0 || !validHex(checkpoint.Hash, sha256.Size*2) {
		return errors.New("audit: invalid external checkpoint")
	}
	_, err := load(root, &checkpoint)
	return err
}

func load(root *os.Root, checkpoint *Checkpoint) (state, error) {
	head, err := readHead(root)
	if errors.Is(err, fs.ErrNotExist) {
		if _, statErr := root.Lstat(logName); errors.Is(statErr, fs.ErrNotExist) {
			return state{}, errUninitialized
		} else if statErr != nil {
			return state{}, statErr
		}
		return state{}, errors.New("audit: head is missing")
	}
	if err != nil {
		return state{}, err
	}
	if checkpoint != nil && checkpoint.Seq > head.Seq {
		return state{}, errors.New("audit: local head predates external checkpoint")
	}
	f, _, err := openPrivate(root, logName, os.O_RDONLY)
	if err != nil {
		return state{}, err
	}
	defer f.Close()

	last := Checkpoint{Hash: zeroHash}
	var size int64
	reader := bufio.NewReaderSize(f, maxLine)
	for {
		line, err := reader.ReadSlice('\n')
		if err == io.EOF && len(line) == 0 {
			break
		}
		if err == io.EOF || err == bufio.ErrBufferFull {
			return state{}, fmt.Errorf("audit: incomplete or oversized record at sequence %d", last.Seq+1)
		}
		if err != nil {
			return state{}, err
		}
		var e event
		if json.Unmarshal(line, &e, json.RejectUnknownMembers(true)) != nil || e.Seq != last.Seq+1 || e.Seq > head.Seq ||
			e.PrevHash != last.Hash || e.Time.IsZero() || e.PolicyVersion < 1 || !validMetadata(e.Profile, e.Action, e.Status) ||
			(e.CorrelationID != "" && !validHex(e.CorrelationID, correlationIDLen)) {
			return state{}, fmt.Errorf("audit: invalid record at sequence %d", last.Seq+1)
		}
		canonical, hash, err := encodeEvent(e)
		if err != nil {
			return state{}, err
		}
		if e.Hash != hash || !bytes.Equal(line, canonical) {
			return state{}, fmt.Errorf("audit: integrity mismatch at sequence %d", e.Seq)
		}
		last = Checkpoint{Seq: e.Seq, Hash: hash}
		if checkpoint != nil && checkpoint.Seq == last.Seq && *checkpoint != last {
			return state{}, errors.New("audit: external checkpoint does not match log")
		}
		size += int64(len(line))
	}
	if last != head {
		return state{}, errors.New("audit: log does not match local head")
	}
	return state{head: head, size: size}, nil
}

func encodeEvent(e event) ([]byte, string, error) {
	e.Hash = ""
	payload, err := json.Marshal(e)
	if err != nil {
		return nil, "", err
	}
	digest := sha256.Sum256(payload)
	e.Hash = hex.EncodeToString(digest[:])
	line, err := json.Marshal(e)
	return append(line, '\n'), e.Hash, err
}

func readHead(root *os.Root) (Checkpoint, error) {
	f, _, err := openPrivate(root, headName, os.O_RDONLY)
	if err != nil {
		return Checkpoint{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxLine+1))
	if err != nil {
		return Checkpoint{}, err
	}
	var head Checkpoint
	if len(data) > maxLine || json.Unmarshal(data, &head, json.RejectUnknownMembers(true)) != nil || !validHex(head.Hash, sha256.Size*2) {
		return Checkpoint{}, errors.New("audit: invalid local head")
	}
	canonical, err := json.Marshal(head)
	if err != nil {
		return Checkpoint{}, err
	}
	if !bytes.Equal(data, append(canonical, '\n')) {
		return Checkpoint{}, errors.New("audit: invalid local head encoding")
	}
	return head, nil
}

func writeHead(root *os.Root, head Checkpoint) error {
	data, err := json.Marshal(head)
	if err != nil {
		return err
	}
	return home.Atomic(root, headName, append(data, '\n'))
}

func openPrivate(root *os.Root, name string, flags int) (*os.File, fs.FileInfo, error) {
	// These names are single path components. Use the directory descriptor to
	// refuse even symlinks whose target stays inside the home.
	dir, err := root.Open(".")
	if err != nil {
		return nil, nil, err
	}
	fd, err := syscall.Openat(int(dir.Fd()), name, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC|syscall.O_NOCTTY, 0600)
	dir.Close()
	if err != nil {
		return nil, nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	f := os.NewFile(uintptr(fd), name)
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if info.Mode() != 0600 || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		f.Close()
		return nil, nil, fmt.Errorf("audit: %s must be a private regular file owned by the current user with one link", name)
	}
	return f, info, nil
}

func syncClose(f *os.File, err error) error {
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

func validMetadata(profile, action string, status int) bool {
	switch profile {
	case "legacy", "connected", "restricted", "air-gapped":
	default:
		return false
	}
	return len(action) <= 64 && actionLabel.MatchString(action) && (status == 0 || status >= 100 && status <= 599)
}

func validHex(hash string, length int) bool {
	if len(hash) != length {
		return false
	}
	for i := range len(hash) {
		b := hash[i]
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return false
		}
	}
	return true
}
