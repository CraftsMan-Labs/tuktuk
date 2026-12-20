package builtin

import (
	"crypto/rand"
	"errors"
	"os"
	"sync"
	"time"
)

var errCheckoutReview = errors.New("review expired, was already used, or is invalid; review the change again")

type checkoutReviewEntry[T any] struct {
	owner   *os.Root
	expires time.Time
	value   T
}

// A review can be confirmed only with an opaque, single-use key issued after
// displaying the exact operation. It is never persisted in the TukTuk home.
type checkoutReviews[T any] struct {
	mu      sync.Mutex
	entries map[string]checkoutReviewEntry[T]
}

func (r *checkoutReviews[T]) remember(owner *os.Root, value T) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	for key, entry := range r.entries {
		if !now.Before(entry.expires) {
			delete(r.entries, key)
		}
	}
	if len(r.entries) >= 64 {
		return "", errors.New("too many pending reviews; confirm a review or let it expire")
	}
	if r.entries == nil {
		r.entries = make(map[string]checkoutReviewEntry[T])
	}
	key := rand.Text()
	r.entries[key] = checkoutReviewEntry[T]{owner: owner, expires: now.Add(3 * time.Minute), value: value}
	return key, nil
}

func (r *checkoutReviews[T]) take(owner *os.Root, key string) (T, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.entries[key]
	if ok && entry.owner == owner {
		delete(r.entries, key)
		if time.Now().Before(entry.expires) {
			return entry.value, nil
		}
	}
	var zero T
	return zero, errCheckoutReview
}

func (r *checkoutReviews[T]) disable(host Host, enabled bool) {
	if !enabled {
		r.mu.Lock()
		defer r.mu.Unlock()
		for key, entry := range r.entries {
			if entry.owner == host.Root {
				delete(r.entries, key)
			}
		}
	}
}
