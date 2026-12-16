package connector_test

import (
	"encoding/json/jsontext"
	"errors"
	"strings"
	"testing"

	"tuktuk/internal/connector"
)

const envelope = `{"version":1,"event":"start","deliveryId":"delivery","payload":{}}`

func TestDecodeStrictEnvelope(t *testing.T) {
	for name, data := range map[string]string{
		"null envelope":           `null`,
		"trailing value":          envelope + `{}`,
		"missing version":         strings.Replace(envelope, `"version":1,`, "", 1),
		"wrong version":           strings.Replace(envelope, `"version":1`, `"version":2`, 1),
		"string version":          strings.Replace(envelope, `"version":1`, `"version":"1"`, 1),
		"bad event ID":            strings.Replace(envelope, `"start"`, `"/start"`, 1),
		"null delivery ID":        strings.Replace(envelope, `"delivery"`, `null`, 1),
		"duplicate event":         strings.Replace(envelope, `"event":`, `"event":"other","event":`, 1),
		"wrong member case":       strings.Replace(envelope, `"deliveryId"`, `"deliveryID"`, 1),
		"routing hint":            strings.Replace(envelope, `"payload":`, `"runId":"run","payload":`, 1),
		"null payload":            strings.Replace(envelope, `{}}`, `null}`, 1),
		"array payload":           strings.Replace(envelope, `{}}`, `[]}`, 1),
		"duplicate payload field": strings.Replace(envelope, `{}}`, `{"x":{"a":1,"\u0061":2}}}`, 1),
		"invalid UTF-8":           strings.Replace(envelope, `{}}`, `{"x":"`+"\xff"+`"}}`, 1),
		"null parent":             strings.Replace(envelope, `"payload":`, `"parentId":null,"payload":`, 1),
		"empty parent":            strings.Replace(envelope, `"payload":`, `"parentId":"","payload":`, 1),
		"malformed parent":        strings.Replace(envelope, `"payload":`, `"parentId":"../other","payload":`, 1),
		"duplicate parent":        strings.Replace(envelope, `"payload":`, `"parentId":"first","parentId":"second","payload":`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := connector.Decode([]byte(data)); !errors.Is(err, connector.ErrInvalid) {
				t.Fatalf("Decode error = %v, want ErrInvalid", err)
			}
		})
	}

	const payload = `{ "runId": "not-a-route", "extra": null, "number": 9007199254740993, "text": "\u0061" }`
	data := strings.Replace(envelope, `"payload":{}`, `"payload": `+payload+"\n", 1)
	e, err := connector.Decode([]byte(data))
	if err != nil || e.Event != "start" || e.DeliveryID != "delivery" || e.ParentID != "" || string(e.Payload) != payload {
		t.Fatalf("Decode = %#v, %v", e, err)
	}

	data = strings.Replace(envelope, `"payload":`, `"parentId":"original","payload":`, 1)
	e, err = connector.Decode([]byte(data))
	if err != nil || e.ParentID != "original" {
		t.Fatalf("Decode with parent = %#v, %v", e, err)
	}
}

func TestConnectorByteLimits(t *testing.T) {
	const payloadLimit = 64 << 10
	payload := `{"x":"` + strings.Repeat("x", payloadLimit-len(`{"x":""}`)) + `"}`
	data := strings.Replace(envelope, `"payload":{}`, `"payload":`+payload, 1)
	data += strings.Repeat(" ", payloadLimit+2048-len(data))
	e, err := connector.Decode([]byte(data))
	if err != nil || len(e.Payload) != payloadLimit {
		t.Fatalf("exact limits: got %d payload bytes, %v", len(e.Payload), err)
	}
	if _, err := connector.Decode([]byte(data + " ")); !errors.Is(err, connector.ErrTooLarge) {
		t.Fatalf("envelope over limit: %v", err)
	}
	payload = strings.Replace(payload, `"}`, `x"}`, 1)
	data = strings.Replace(envelope, `"payload":{}`, `"payload":`+payload, 1)
	if _, err := connector.Decode([]byte(data)); !errors.Is(err, connector.ErrTooLarge) {
		t.Fatalf("payload over limit: %v", err)
	}
	e.Payload = jsontext.Value(payload)
	route := connector.Route{Source: "source", Adapter: "generic", Event: "start", PlanID: "plan"}
	if err := route.Validate(e); !errors.Is(err, connector.ErrTooLarge) {
		t.Fatalf("direct payload over limit: %v", err)
	}
}

func TestValidateAdapterScope(t *testing.T) {
	for _, tc := range []struct {
		name, adapter, event, parent, payload string
		want                                  error
	}{
		{"Salesforce", "salesforce", "start", "", `{"caseId":"X","priority":"high","planId":"untrusted"}`, nil},
		{"missing Salesforce field", "salesforce", "start", "", `{"caseId":"X"}`, connector.ErrInvalid},
		{"empty Salesforce field", "salesforce", "start", "", `{"caseId":"","priority":"high"}`, connector.ErrInvalid},
		{"wrong Salesforce type", "salesforce", "start", "", `{"caseId":"X","priority":1}`, connector.ErrInvalid},
		{"GitHub", "github", "start", "", `{"repository":"o/r","issueNumber":18446744073709551616,"action":"opened"}`, nil},
		{"wrong issue type", "github", "start", "", `{"repository":"o/r","issueNumber":"3","action":"opened"}`, connector.ErrInvalid},
		{"null issue", "github", "start", "", `{"repository":"o/r","issueNumber":null,"action":"opened"}`, connector.ErrInvalid},
		{"zero issue", "github", "start", "", `{"repository":"o/r","issueNumber":0,"action":"opened"}`, connector.ErrInvalid},
		{"negative issue", "github", "start", "", `{"repository":"o/r","issueNumber":-3,"action":"opened"}`, connector.ErrInvalid},
		{"fractional issue", "github", "start", "", `{"repository":"o/r","issueNumber":3.1,"action":"opened"}`, connector.ErrInvalid},
		{"exponent issue", "github", "start", "", `{"repository":"o/r","issueNumber":3e1,"action":"opened"}`, connector.ErrInvalid},
		{"missing GitHub field", "github", "start", "", `{"repository":"o/r","issueNumber":3}`, connector.ErrInvalid},
		{"generic", "generic", "start", "", `{"actor":"operator","payload":null}`, nil},
		{"callback bypasses adapter schema", "salesforce", "ack", "original", `{"received":true}`, nil},
		{"callback requires parent", "salesforce", "ack", "", `{}`, connector.ErrInvalid},
		{"start forbids parent", "generic", "start", "original", `{}`, connector.ErrInvalid},
		{"wrong route", "api", "start", "", `{}`, connector.ErrDenied},
		{"wrong event", "generic", "other", "", `{}`, connector.ErrDenied},
		{"malformed direct event", "generic", "start", "", `{"x":1,"x":2}`, connector.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := connector.Route{Source: "source", Adapter: tc.adapter, Event: "start", PlanID: "plan",
				Callback: &connector.Callback{Event: "ack", Signal: "confirmed", Key: "order"}}
			event := connector.Event{Version: 1, Event: tc.event, DeliveryID: "delivery", ParentID: tc.parent, Payload: jsontext.Value(tc.payload)}
			if err := route.Validate(event); !errors.Is(err, tc.want) {
				t.Fatalf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}
