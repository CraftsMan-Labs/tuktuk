package engine

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"time"

	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
	"tuktuk/internal/store"
)

type SignalRequest struct {
	TaskID    string         `json:"taskId"`
	Signal    string         `json:"signal"`
	Key       string         `json:"key"`
	Version   int            `json:"version"`
	Value     jsontext.Value `json:"value"`
	CommandID string         `json:"commandId"`
}

type SignalResult string

type signalWait struct {
	Name  string `json:"name"`
	Key   string `json:"key"`
	Until string `json:"until,omitempty"`
}

type signalData struct {
	Name       string         `json:"name"`
	Key        string         `json:"key"`
	Version    int            `json:"version"`
	Value      jsontext.Value `json:"value,omitzero"`
	Digest     string         `json:"digest,omitempty"`
	Actor      string         `json:"actor"`
	CommandID  string         `json:"commandId"`
	ReceivedAt time.Time      `json:"receivedAt"`
	Event      string         `json:"event,omitempty"`
	ParentID   string         `json:"parentId,omitempty"`
}

// Only the journal contains the value. Retain enough to recognize retries after
// consumption, rejection or an intervening branch that bypassed the wait.
type receipt struct {
	seq     int
	command command
	taskID  string
	digest  string
}

func (s *signalData) fingerprint() (string, error) {
	if s.Version != 1 || !plan.ValidID(s.Name) || !plan.ValidID(s.Key) || !plan.ValidID(s.CommandID) || len(s.Value) > plan.MaxInput || s.Value.Kind() != '{' {
		return "", ErrInvalid
	}
	hash, err := digest("signal", s.Value)
	if err != nil {
		return "", ErrInvalid
	}
	return hash, nil
}

func (r *run) target(t *task, s *signalData, hash string) (plan.Step, SignalResult, error) {
	for step, old := range r.receipts {
		if old.command == (command{s.Actor, s.CommandID}) {
			pinned := r.plan.Steps[step]
			if old.taskID == t.ID && pinned.Signal == s.Name && pinned.Key == s.Key && old.digest == hash {
				return pinned, "duplicate", nil
			}
			return plan.Step{}, "", ErrConflict
		}
	}
	if r.legacyRejected || t.Blocked() || (t.State != "pending" && t.State != "waiting" && t.State != "sleeping") {
		return plan.Step{}, "", ErrConflict
	}
	target, ok := r.plan.SignalFrom(t.StepID, s.Name, s.Key)
	if !ok || r.receipts[target.ID].seq != 0 {
		return plan.Step{}, "", ErrConflict
	}
	return target, "delivered", nil
}

func (e *Engine) Signal(actor, id string, c SignalRequest) (SignalResult, View, error) {
	if !operatorCommand(actor, policy.SignalDeliver, id) {
		return "", View{}, policy.ErrDenied
	}
	if !e.beginWork() {
		return "", View{}, ErrStopping
	}
	defer e.endWork()
	if !plan.ValidID(c.TaskID) || (c.TaskID != id && !strings.HasPrefix(c.TaskID, "c-")) {
		return "", View{}, ErrInvalid
	}
	s := &signalData{Name: c.Signal, Key: c.Key, Version: c.Version, Value: c.Value, Actor: actor, CommandID: c.CommandID}
	hash, err := s.fingerprint()
	if err != nil {
		return "", View{}, err
	}
	r := e.lookup(id)
	if r == nil {
		return "", View{}, ErrMissing
	}
	r.mu.Lock()
	t := r.byID[c.TaskID]
	if t == nil {
		r.mu.Unlock()
		return "", View{}, ErrConflict
	}
	if !r.ownsStep(t, t.StepID) || !liveAuthorization(policy.AuthenticatedOperator(actor), policy.SignalDeliver, policy.SignalTarget{
		TaskRef: policy.TaskRef{Run: r.ID, Task: c.TaskID, Step: t.StepID}, Name: c.Signal, Key: c.Key,
	}).Permits(0) {
		r.mu.Unlock()
		return "", View{}, policy.ErrDenied
	}
	result, advance, err := e.receive(r, t, s, hash)
	if !advance {
		v, err := e.commandView(r, err)
		r.mu.Unlock()
		return result, v, err
	}
	r.mu.Unlock()
	v, runErr := e.advance(r)
	if runErr != nil {
		return "", View{}, runErr
	}
	return result, v, err
}

// Sample time and choose the winner under the same lock as the timer. An
// expired future step must never advance the current step (e.g. an approval).
func (e *Engine) receive(r *run, task *task, s *signalData, hash string) (SignalResult, bool, error) {
	target, result, err := r.target(task, s, hash)
	if result == "duplicate" {
		return result, false, nil
	}
	if r.fault != nil {
		return "", false, r.fault
	}
	if err != nil {
		return result, false, err
	}
	s.ReceivedAt = e.now().UTC()
	if r.deadlineDue(s.ReceivedAt) {
		e.reschedule()
		return "", false, ErrConflict
	}
	active := task.StepID == target.ID
	if expired(target, s.ReceivedAt) {
		if active {
			timeout, _ := r.signalStep(task, target, &s.ReceivedAt)
			if err := e.commit(r, timeout); err != nil {
				return "", false, err
			}
		}
		return "", active, ErrConflict
	}
	t := task.change("signal.received", task.Checkpoint)
	t.Signal = s
	event, err := r.history.Append(e.root, r.ID, "task.transition", t)
	if err == nil {
		r.installReceipt(event, task.ID, target.ID, s, hash)
	}
	r.notify(err)
	if err != nil {
		return "", false, err
	}
	return result, active, nil
}

func projection(t change, hash string) (jsontext.Value, error) {
	metadata := *t.Signal
	metadata.Value = nil
	metadata.Digest = hash
	t.Signal = &metadata
	return json.Marshal(t)
}

func (r *run) installReceipt(event store.Event, taskID, step string, s *signalData, hash string) {
	if r.receipts == nil {
		r.receipts = make(map[string]receipt)
	}
	r.receipts[step] = receipt{event.Seq, command{s.Actor, s.CommandID}, taskID, hash}
	r.recordReceiptProjection(event.Seq, hash)
	r.modern = true
}

func (r *run) replayReceipt(event store.Event, task *task, t change) error {
	s := t.Signal
	if s == nil || s.Digest != "" || s.ReceivedAt.IsZero() || s.ReceivedAt.Location() != time.UTC || !r.receiptActorAllowed(task, s) {
		return ErrConflict
	}
	expected := task.change("signal.received", task.Checkpoint)
	expected.Signal = s
	if !canonical(event.Payload, expected) {
		return ErrConflict
	}
	hash, err := s.fingerprint()
	if err != nil {
		return err
	}
	target, result, err := r.target(task, s, hash)
	if err != nil || result != "delivered" || expired(target, s.ReceivedAt) || r.deadlineDue(s.ReceivedAt) {
		return ErrConflict
	}
	r.installReceipt(event, task.ID, target.ID, s, hash)
	return nil
}

func expired(s plan.Step, now time.Time) bool { return s.Until != nil && !now.Before(*s.Until) }

func (r *run) signalStep(task *task, s plan.Step, expiredAt *time.Time) (change, bool) {
	if seq := r.receipts[s.ID].seq; seq != 0 {
		t := task.change("signal.consumed", executable(s.OnSignal))
		t.ReceiptSeq = seq
		return t, true
	}
	if expiredAt != nil {
		t := task.change("signal.timeout", executable(s.OnTimeout))
		t.ExpiredAt = expiredAt
		return t, true
	}
	if task.State == "sleeping" {
		return change{}, false
	}
	t := task.change("signal.sleeping", Checkpoint{"sleeping", s.ID, "signal"})
	t.Wait = signalWait{Name: s.Signal, Key: s.Key}
	if s.Until != nil {
		t.Wait.Until = s.Until.Format(time.RFC3339Nano)
	}
	return t, true
}
