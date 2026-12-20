package engine

import (
	"encoding/json/v2"
	"fmt"
	"sort"

	"tuktuk/internal/store"
)

const maxHistoryPage = 128

type receiptProjection struct {
	seq    int
	digest string
}

func (r *run) recordReceiptProjection(seq int, digest string) {
	r.projectedReceipts = append(r.projectedReceipts, receiptProjection{seq, digest})
}

// Page returns at most limit events following the supplied sequence, with
// the committed end and a wake-up channel captured with the public run state.
func (e *Engine) Page(id string, after, limit int) (View, <-chan struct{}, error) {
	if limit < 1 || limit > maxHistoryPage {
		return View{}, nil, ErrInvalid
	}
	return e.snapshot(id, after, limit)
}

func (e *Engine) snapshot(id string, after, limit int) (View, <-chan struct{}, error) {
	r := e.lookup(id)
	if r == nil {
		return View{}, nil, ErrMissing
	}
	r.mu.Lock()
	if after < 0 || after > r.history.Len() {
		r.mu.Unlock()
		return View{}, nil, ErrInvalid
	}
	v, changed, fault := r.view(), r.changed, r.fault
	// Both indexes are append-only. The copied prefixes stay valid even if
	// another goroutine commits while this reader is fetching its events.
	history, projections := *r.history, r.projectedReceipts
	r.mu.Unlock()

	end := v.LastSeq
	if limit > 0 && limit < end-after {
		end = after + limit
	}
	events, err := e.readHistory(id, history, projections, after, end)
	if err != nil {
		return View{}, nil, err
	}
	v.Events = events
	return v, changed, fault
}

// commandView keeps traditional command responses complete. It captures state
// under the caller's run lock, then releases the lock during journal reads.
func (e *Engine) commandView(r *run, commandErr error) (View, error) {
	v := r.view()
	if e.omitHistory {
		return v, commandErr
	}
	history, projections := *r.history, r.projectedReceipts
	r.mu.Unlock()
	events, err := e.readHistory(v.ID, history, projections, 0, v.LastSeq)
	r.mu.Lock()
	if err != nil {
		return View{}, err
	}
	v.Events = events
	return v, commandErr
}

func (e *Engine) readHistory(id string, history store.Journal, projections []receiptProjection, after, end int) ([]store.Event, error) {
	if end > after {
		if err := e.quota.Admit(history.RangeBytes(after, end)); err != nil {
			return nil, err
		}
	}
	events, err := history.Read(e.root, id, after, end)
	if err != nil {
		return nil, fmt.Errorf("run %s: %w", id, err)
	}
	first := sort.Search(len(projections), func(i int) bool { return projections[i].seq > after })
	for _, receipt := range projections[first:] {
		if receipt.seq > end {
			break
		}
		event := &events[receipt.seq-after-1]
		// The journal stores the private receipt. Its projection keeps the
		// chain identifiers but replaces the value with the replayed digest.
		var c change
		if err := json.Unmarshal(event.Payload, &c, json.RejectUnknownMembers(true)); err != nil {
			return nil, err
		}
		event.Payload, err = projection(c, receipt.digest)
		if err != nil {
			return nil, err
		}
	}
	return events, nil
}
