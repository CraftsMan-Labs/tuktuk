package store

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"runtime/metrics"
	"sync/atomic"

	"tuktuk/internal/home"
)

var ErrCapacity = errors.New("TukTuk resource budget exhausted")

// A single quota belongs to the open home, not to a command, run or client.
// A nil quota preserves the behavior of installations without limits.json.
type Quota struct {
	remaining atomic.Int64
	memory    int64
}

func OpenQuota(root *os.Root) (*Quota, error) {
	data, err := home.ReadPrivateConfig(root, "limits.json")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var limits struct {
		Version int   `json:"version"`
		Memory  int64 `json:"maxMemoryBytes"`
		Journal int64 `json:"maxJournalBytes"`
	}
	if json.Unmarshal(data, &limits, json.RejectUnknownMembers(true)) != nil ||
		limits.Version != 1 || limits.Memory <= 0 || limits.Journal <= 0 {
		return nil, errors.New("invalid limits.json: require version 1 and positive maxMemoryBytes and maxJournalBytes")
	}
	q := &Quota{memory: limits.Memory}
	q.remaining.Store(limits.Journal)
	return q, nil
}

// Reserve charges physical journal file bytes, including framing. There is no
// release until locked maintenance and recovery establish a new disk baseline.
func (q *Quota) Reserve(n int64) error {
	if q == nil {
		return nil
	}
	for {
		available := q.remaining.Load()
		if n < 0 || n > available {
			return ErrCapacity
		}
		if q.remaining.CompareAndSwap(available, available-n) {
			return nil
		}
	}
}

// Admit compares Go-managed memory (the same measure as GOMEMLIMIT) plus
// known input size with the configured threshold. Not a substitute for the
// kernel's MemoryMax: decoding and concurrent callers can allocate further.
func (q *Quota) Admit(bytes int64) error {
	if q == nil {
		return nil
	}
	samples := [...]metrics.Sample{
		{Name: "/memory/classes/total:bytes"},
		{Name: "/memory/classes/heap/released:bytes"},
	}
	metrics.Read(samples[:])
	used := samples[0].Value.Uint64() - samples[1].Value.Uint64()
	if bytes < 0 || bytes > q.memory || used >= uint64(q.memory-bytes) {
		return ErrCapacity
	}
	return nil
}

// RangeBytes counts the original journal bytes, even for compacted runs.
func (j Journal) RangeBytes(after, end int) int64 {
	return j.offset(end) - j.offset(after)
}
