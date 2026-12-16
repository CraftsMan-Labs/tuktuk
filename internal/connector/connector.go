// Package connector authenticates and validates events from local bridges.
package connector

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"

	"tuktuk/internal/plan"
)

const (
	MaxPayloadBytes  = 64 << 10
	MaxEnvelopeBytes = MaxPayloadBytes + 2048
)

var (
	ErrDenied   = errors.New("connector route denied")
	ErrInvalid  = errors.New("invalid connector event")
	ErrTooLarge = fmt.Errorf("%w: byte limit exceeded", ErrInvalid)
)

// Route is the public, key-free scope of a source's grant.
type Route struct {
	Source   string    `json:"source"`
	Adapter  string    `json:"adapter"`
	Event    string    `json:"event"`
	PlanID   string    `json:"planId"`
	Callback *Callback `json:"callback,omitempty"`
}

type Callback struct {
	Event  string `json:"event"`
	Signal string `json:"signal"`
	Key    string `json:"key"`
}

func (r Route) Valid() bool {
	switch r.Adapter {
	case "salesforce", "github", "generic":
	default:
		return false
	}
	if !plan.ValidID(r.Source) || !plan.ValidID(r.Event) || !plan.ValidID(r.PlanID) {
		return false
	}
	c := r.Callback
	return c == nil || (c.Event != r.Event && plan.ValidID(c.Event) && plan.ValidID(c.Signal) && plan.ValidID(c.Key))
}

type Event struct {
	Version    int            `json:"version"`
	Event      string         `json:"event"`
	DeliveryID string         `json:"deliveryId"`
	ParentID   string         `json:"parentId,omitempty"`
	Payload    jsontext.Value `json:"payload"`
}

// Decode reads a strict versioned envelope without normalizing the payload.
func Decode(data []byte) (Event, error) {
	if len(data) > MaxEnvelopeBytes {
		return Event{}, ErrTooLarge
	}
	var wire struct {
		Version    int            `json:"version"`
		Event      string         `json:"event"`
		DeliveryID string         `json:"deliveryId"`
		ParentID   jsontext.Value `json:"parentId"`
		Payload    jsontext.Value `json:"payload"`
	}
	if json.Unmarshal(data, &wire, json.RejectUnknownMembers(true)) != nil {
		return Event{}, ErrInvalid
	}
	e := Event{Version: wire.Version, Event: wire.Event, DeliveryID: wire.DeliveryID, Payload: wire.Payload}
	if wire.ParentID != nil && (json.Unmarshal(wire.ParentID, &e.ParentID) != nil || e.ParentID == "") {
		return Event{}, ErrInvalid
	}
	if err := e.validateEnvelope(); err != nil {
		return Event{}, err
	}
	return e, nil
}

func (e Event) validateEnvelope() error {
	if len(e.Payload) > MaxPayloadBytes {
		return ErrTooLarge
	}
	if e.Version != 1 || !plan.ValidID(e.Event) || !plan.ValidID(e.DeliveryID) ||
		(e.ParentID != "" && !plan.ValidID(e.ParentID)) || e.Payload.Kind() != '{' {
		return ErrInvalid
	}
	return nil
}

// Validate checks the event's scope and payload schema, including for events
// constructed by callers rather than read by Decode.
func (r Route) Validate(e Event) error {
	if !r.Valid() {
		return ErrDenied
	}
	if err := e.validateEnvelope(); err != nil {
		return err
	}
	switch {
	case e.Event == r.Event:
		if e.ParentID != "" || !r.validStartPayload(e.Payload) {
			return ErrInvalid
		}
	case r.Callback != nil && e.Event == r.Callback.Event:
		if e.ParentID == "" || !e.Payload.IsValid() {
			return ErrInvalid
		}
	default:
		return ErrDenied
	}
	return nil
}

func (r Route) validStartPayload(payload jsontext.Value) bool {
	switch r.Adapter {
	case "salesforce":
		var p struct {
			CaseID   string `json:"caseId"`
			Priority string `json:"priority"`
		}
		return json.Unmarshal(payload, &p) == nil && p.CaseID != "" && p.Priority != ""
	case "github":
		var p struct {
			Repository  string         `json:"repository"`
			IssueNumber jsontext.Value `json:"issueNumber"`
			Action      string         `json:"action"`
		}
		if json.Unmarshal(payload, &p) != nil || p.Repository == "" || p.Action == "" {
			return false
		}
		// Keep integers exact without imposing a machine integer range.
		n := p.IssueNumber
		return len(n) > 0 && n[0] >= '1' && n[0] <= '9' && bytes.IndexAny(n, ".eE") < 0
	default:
		return payload.IsValid()
	}
}
