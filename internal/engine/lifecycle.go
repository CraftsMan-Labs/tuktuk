package engine

import (
	"context"
	"errors"
	"sync"
)

const maxActiveWork = 4

var ErrStopping = errors.New("engine is stopping")

// The service context is independent of the command's transport. Admission
// counts whole commands; slots count only active computation and dispatch.
type lifecycle struct {
	ctx    context.Context
	cancel context.CancelFunc
	slots  chan struct{}
	mu     sync.Mutex
	work   sync.WaitGroup
}

func newLifecycle(parent context.Context) lifecycle {
	ctx, cancel := context.WithCancel(parent)
	return lifecycle{ctx: ctx, cancel: cancel, slots: make(chan struct{}, maxActiveWork)}
}

func (e *Engine) beginWork() bool {
	l := &e.life
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctx.Err() != nil {
		return false
	}
	l.work.Add(1)
	return true
}

func (e *Engine) endWork() { e.life.work.Done() }

// Stop closes admission and interrupts work that can be cancelled. It does
// not replace durable stop commands or discard an in-flight result.
func (e *Engine) Stop() {
	l := &e.life
	l.mu.Lock()
	l.cancel()
	l.mu.Unlock()
}

// Wait joins admitted work after Stop. The caller must keep the home open and
// locked until Wait returns.
func (e *Engine) Wait() { e.life.work.Wait() }

// taskWorkLocked returns with r.mu held. Register the task before waiting so
// a committed stop can interrupt both the wait and the eventual operation.
func (e *Engine) taskWorkLocked(r *run, t *task) (context.Context, bool) {
	if r.fault != nil || t.Blocked() || e.life.ctx.Err() != nil {
		return nil, false
	}
	deadline := r.deadline()
	var ctx context.Context
	var cancel context.CancelFunc
	if deadline.IsZero() {
		ctx, cancel = context.WithCancel(e.life.ctx)
	} else {
		left := deadline.Sub(e.now())
		if left <= 0 {
			return nil, false
		}
		ctx, cancel = context.WithTimeout(e.life.ctx, left)
	}
	if r.activeWork == nil {
		r.activeWork = make(map[*task]context.CancelFunc)
	}
	r.activeWork[t] = cancel
	r.mu.Unlock()
	acquired := false
	select {
	case e.life.slots <- struct{}{}:
		acquired = true
	case <-ctx.Done():
	}
	r.mu.Lock()
	if acquired && ctx.Err() == nil && r.fault == nil && !t.Blocked() &&
		(deadline.IsZero() || e.now().Before(deadline)) {
		return ctx, true
	}
	if acquired {
		<-e.life.slots
	}
	delete(r.activeWork, t)
	cancel()
	return nil, false
}

func (e *Engine) finishTaskWorkLocked(r *run, t *task) {
	r.activeWork[t]()
	delete(r.activeWork, t)
	<-e.life.slots
}
