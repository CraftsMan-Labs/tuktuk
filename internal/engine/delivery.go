package engine

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"strings"

	"tuktuk/internal/connector"
	"tuktuk/internal/deployment"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

const connectorActorPrefix = "connector:"

var errInvalidConnectorSnapshot = errors.New("invalid connector run snapshot")

// Delivery acknowledges a durable intake without exposing workflow state.
type Delivery struct {
	RunID  string `json:"runId"`
	Result string `json:"result"`
}

// Deliver accepts an event on an authenticated route. The caller verifies the
// transport and supplies the current grant; the journal pins the route, not its key.
func (e *Engine) Deliver(route connector.Route, event connector.Event) (Delivery, error) {
	if err := route.Validate(event); err != nil {
		return Delivery{}, err
	}
	profile, err := deployment.Current()
	if err != nil || (profile != deployment.Legacy && profile != deployment.Connected) {
		return Delivery{}, connector.ErrDenied
	}
	if !e.beginWork() {
		return Delivery{}, ErrStopping
	}
	defer e.endWork()
	actor := connectorActorPrefix + route.Source
	if event.ParentID != "" {
		return e.deliverCallback(route, event, actor)
	}
	scope := policy.SourceScope{Route: route}
	if !liveAuthorization(policy.AuthenticatedSource(scope), policy.RunStart, policy.StartTarget{
		Source: route.Source, Adapter: route.Adapter, Plan: route.PlanID, Event: event.Event,
	}).Permits(0) {
		return Delivery{}, connector.ErrDenied
	}
	return e.deliverStart(route, event, actor)
}

func (e *Engine) deliverStart(route connector.Route, event connector.Event, actor string) (Delivery, error) {
	metadata, err := json.Marshal(route)
	if err != nil {
		return Delivery{}, err
	}
	hash, err := digest(string(metadata), event.Payload)
	if err != nil {
		return Delivery{}, connector.ErrInvalid
	}
	r, created, err := e.getOrCreate(command{actor, event.DeliveryID}, route.PlanID, hash, event.Payload, metadata)
	if err != nil {
		return Delivery{}, err
	}
	if !created {
		return Delivery{r.ID, "duplicate"}, nil
	}

	r.mu.Lock()
	e.drainIntakeLocked(r)
	r.mu.Unlock()
	return Delivery{r.ID, "started"}, nil
}

func (e *Engine) deliverCallback(route connector.Route, event connector.Event, actor string) (Delivery, error) {
	e.mu.RLock()
	r := e.starts[command{actor, event.ParentID}]
	e.mu.RUnlock()
	if r == nil {
		return Delivery{}, ErrMissing
	}
	if !sameRoute(*r.Connector, route) {
		return Delivery{}, ErrConflict
	}
	s := &signalData{
		Name: route.Callback.Signal, Key: route.Callback.Key, Version: event.Version,
		Value: event.Payload, Actor: actor, CommandID: event.DeliveryID, Event: event.Event, ParentID: event.ParentID,
	}
	hash, err := s.fingerprint()
	if err != nil {
		return Delivery{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	scope := policy.SourceScope{Route: *r.Connector, Run: r.ID, Parent: r.startCommandID}
	t := r.tasks[0]
	if !liveAuthorization(policy.AuthenticatedSource(scope), policy.SignalDeliver, policy.SignalTarget{
		TaskRef: policy.TaskRef{Run: r.ID, Task: t.ID, Step: t.StepID},
		Source:  route.Source, Name: s.Name, Key: s.Key, Event: s.Event, Parent: s.ParentID,
	}).Permits(0) {
		return Delivery{}, connector.ErrDenied
	}
	result, advance, err := e.receive(r, t, s, hash)
	if advance {
		e.drainIntakeLocked(r)
	}
	if err != nil {
		return Delivery{}, err
	}
	return Delivery{r.ID, string(result)}, nil
}

// Acknowledgement depends on the durable intake, not later workflow outcomes.
// A current drain will observe the commit. Never join it here: a receiver can
// send a callback to the engine while that drain is waiting on its response.
func (e *Engine) drainIntakeLocked(r *run) {
	if r.draining == nil {
		e.drainLocked(r)
	}
}

func sameRoute(a, b connector.Route) bool {
	return a.Source == b.Source && a.Adapter == b.Adapter && a.Event == b.Event && a.PlanID == b.PlanID &&
		(a.Callback == nil && b.Callback == nil || a.Callback != nil && b.Callback != nil && *a.Callback == *b.Callback)
}

func restoreConnector(p *plan.Plan, c creation) (*connector.Route, error) {
	if c.Connector == nil {
		// Older local callers could record other actor names. Do not
		// reinterpret those snapshots as source authority.
		if strings.HasPrefix(c.Actor, connectorActorPrefix) {
			return nil, errInvalidConnectorSnapshot
		}
		return nil, nil
	}
	var route connector.Route
	if c.Connector.Kind() != '{' || json.Unmarshal(c.Connector, &route, json.RejectUnknownMembers(true)) != nil ||
		c.Actor != connectorActorPrefix+route.Source || p.ID != route.PlanID ||
		route.Validate(connector.Event{Version: 1, Event: route.Event, DeliveryID: c.CommandID, Payload: c.Input}) != nil {
		return nil, errInvalidConnectorSnapshot
	}
	// Only the writer's typed route metadata belongs in a connector snapshot.
	// In particular, an omitted callback is different from an explicit null.
	metadata, err := json.Marshal(route)
	if err != nil || !bytes.Equal(metadata, c.Connector) {
		return nil, errInvalidConnectorSnapshot
	}
	if cb := route.Callback; cb != nil {
		if _, ok := p.SignalFrom(p.Start, cb.Signal, cb.Key); !ok {
			return nil, connector.ErrDenied
		}
	}
	return &route, nil
}

func (r *run) receiptActorAllowed(t *task, s *signalData) bool {
	if policy.RecordedOperator(s.Actor, policy.SignalDeliver) {
		return s.Event == "" && s.ParentID == ""
	}
	route := r.Connector
	return route != nil && route.Callback != nil && t == r.tasks[0] &&
		s.Actor == connectorActorPrefix+route.Source && s.ParentID == r.startCommandID &&
		s.Event == route.Callback.Event && s.Name == route.Callback.Signal && s.Key == route.Callback.Key
}

func (r *run) summary() Summary {
	s := r.Summary
	if s.Connector != nil {
		route := *s.Connector
		if route.Callback != nil {
			callback := *route.Callback
			route.Callback = &callback
		}
		s.Connector = &route
	}
	return s
}
