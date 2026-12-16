package engine

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"tuktuk/internal/connector"
	"tuktuk/internal/home"
	"tuktuk/internal/policy"
	"tuktuk/internal/store"
)

const intakeWorkflow = `{"version":1,"id":"flow","start":"priority","steps":[
 {"id":"priority","type":"branch","field":"priority","equals":"high","onTrue":"send","onFalse":"skip"},
 {"id":"send","type":"effect","action":"notify","body":{"configured":true},"next":"wait"},
 {"id":"wait","type":"signal","signal":"received","key":"order","onSignal":"yes"},
 {"id":"yes","type":"end"},{"id":"skip","type":"end"}]}`

func intakeRoute() connector.Route {
	return connector.Route{
		Source: "crm", Adapter: "generic", Event: "updated", PlanID: "flow",
		Callback: &connector.Callback{Event: "acknowledged", Signal: "received", Key: "order"},
	}
}

var intakeStart = connector.Event{
	Version: 1, Event: "updated", DeliveryID: "one", Payload: jsontext.Value(`{"priority":"high","n":9007199254740993}`),
}

var intakeCallback = connector.Event{
	Version: 1, Event: "acknowledged", DeliveryID: "one", ParentID: "one", Payload: jsontext.Value(`{"private":"private-data","n":9007199254740993}`),
}

func mustDeliver(t *testing.T, e *Engine, route connector.Route, event connector.Event, result string) Delivery {
	t.Helper()
	got, err := e.Deliver(route, event)
	if err != nil || got.RunID == "" || got.Result != result {
		t.Fatalf("delivery = %+v, %v; want %s", got, err, result)
	}
	return got
}

func TestConnectorConcurrentStartAndReentrantCallback(t *testing.T) {
	root, e := setup(t)
	route := intakeRoute()
	received := make(chan Delivery, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		duplicate, err := e.Deliver(route, intakeStart)
		if err != nil || duplicate.Result != "duplicate" {
			t.Errorf("receiver retry = %+v, %v", duplicate, err)
		}
		callback, err := e.Deliver(route, intakeCallback)
		if err != nil || callback.Result != "delivered" || callback.RunID != duplicate.RunID {
			t.Errorf("receiver callback = %+v, %v", callback, err)
		}
		select {
		case received <- callback:
		default:
			t.Error("effect dispatched twice")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	if err := home.Atomic(root, "workflows/flow.json", []byte(intakeWorkflow)); err != nil {
		t.Fatal(err)
	}
	grant := fmt.Sprintf(`{"notify":{"url":%q,"strategy":"manual"}}`, receiver.URL+"/notify")
	if err := home.Atomic(root, "effects.json", []byte(grant)); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	results := make(chan Delivery, 12)
	for range cap(results) {
		wg.Go(func() {
			got, err := e.Deliver(route, intakeStart)
			if err != nil {
				t.Error(err)
			}
			results <- got
		})
	}
	wg.Wait()
	close(results)
	select {
	case callback := <-received:
		counts := map[string]int{}
		for got := range results {
			if got.RunID != callback.RunID {
				t.Fatal("intake forked a run", got, callback)
			}
			counts[got.Result]++
		}
		if counts["started"] != 1 || counts["duplicate"] != 11 || len(e.List()) != 1 {
			t.Fatal(counts, e.List())
		}
		outcome(t, e, callback.RunID, "yes")
	default:
		t.Fatal("start payload did not select and dispatch the effect")
	}
}

func TestConnectorStartAppendFailureRequiresRecovery(t *testing.T) {
	root, e := setup(t)
	route := intakeRoute()
	if err := home.Atomic(root, "workflows/flow.json", []byte(intakeWorkflow)); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename("runs", "runs-saved"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Deliver(route, intakeStart); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expected creation append to fail", err)
	}
	if err := root.Rename("runs-saved", "runs"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Deliver(route, intakeStart); !errors.Is(err, os.ErrNotExist) || len(e.List()) != 0 {
		t.Fatal("retry reused an uncertain command before recovery", err)
	}
	recovered, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	mustDeliver(t, recovered, route, intakeStart, "started")
}

func TestConnectorCallbackDuringEffectReview(t *testing.T) {
	root, e := setup(t)
	route := intakeRoute()
	if err := home.Atomic(root, "workflows/flow.json", []byte(intakeWorkflow)); err != nil {
		t.Fatal(err)
	}
	sent := make(chan string, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		select {
		case sent <- string(body):
		default:
			t.Error("effect dispatched twice")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	grant := fmt.Sprintf(`{"notify":{"url":%q,"strategy":"manual","gate":{"version":"v1","allowEdit":false,"hooks":[{"type":"review"}]}}}`, receiver.URL+"/notify")
	if err := home.Atomic(root, "effects.json", []byte(grant)); err != nil {
		t.Fatal(err)
	}
	started := mustDeliver(t, e, route, intakeStart, "started")
	v, _, err := e.Snapshot(started.RunID, 0)
	if err != nil || v.Task.Review == nil || v.Task.Phase != "review" {
		t.Fatal(v.Task, err)
	}
	rv := v.Task.Review
	approve := ReviewRequest{TaskID: v.ID, StepID: rv.StepID, ApprovalSeq: rv.ApprovalSeq, Digest: rv.Digest, PolicyDigest: rv.PolicyDigest, Decision: "approve", CommandID: "approve"}
	actor := connectorActorPrefix + route.Source
	if _, err := e.Review(actor, v.ID, approve); !errors.Is(err, policy.ErrDenied) {
		t.Fatal("connector was allowed to approve", err)
	}
	if _, _, err := e.Signal(actor, v.ID, delivery(v.ID)); !errors.Is(err, policy.ErrDenied) {
		t.Fatal("connector was allowed to use operator signals", err)
	}
	mustDeliver(t, e, route, intakeCallback, "delivered")
	select {
	case <-sent:
		t.Fatal("callback bypassed policy review")
	default:
	}
	e, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	v, err = e.Review(operator, v.ID, approve)
	if err != nil || v.Status != "completed" {
		t.Fatal(v.Task, err)
	}
	select {
	case body := <-sent:
		if body != `{"configured":true}` {
			t.Fatalf("receiver got %s, not the configured body", body)
		}
	default:
		t.Fatal("approved effect was not dispatched")
	}
	outcome(t, e, v.ID, "yes")
	mustDeliver(t, e, route, intakeCallback, "duplicate")
	raw, err := json.Marshal(v)
	if err != nil || !bytes.Contains(raw, []byte(`"actor":"connector:crm"`)) ||
		!bytes.Contains(raw, []byte(`"parentId":"one"`)) || !bytes.Contains(raw, []byte(`"event":"acknowledged"`)) {
		t.Fatalf("callback provenance missing: %s (%v)", raw, err)
	}
}

func TestConnectorRouteIsolationAndReplay(t *testing.T) {
	now := deadline.Add(-time.Hour)
	root, e := signalEngine(t, &now)
	route := intakeRoute()
	const childSignal = `{"version":1,"id":"flow","start":"fork","steps":[
 {"id":"fork","type":"parallel","children":["wait","other"],"join":"allSettled","next":"done"},
 {"id":"wait","type":"signal","signal":"received","key":"order","onSignal":"yes"},
 {"id":"yes","type":"end"},{"id":"other","type":"end"},{"id":"done","type":"end"}]}`
	if err := home.Atomic(root, "workflows/flow.json", []byte(childSignal)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Deliver(route, intakeStart); !errors.Is(err, connector.ErrDenied) || len(e.List()) != 0 {
		t.Fatal("start accepted a child-only callback target", err)
	}
	workflow(t, e, "wait", deadline)
	first := mustDeliver(t, e, route, intakeStart, "started")
	other := route
	other.Source = "other"
	if _, err := e.Deliver(other, intakeCallback); !errors.Is(err, ErrMissing) {
		t.Fatal("callback crossed source scope", err)
	}
	if v := startWait(t, e, intakeStart.DeliveryID); v.ID == first.RunID || v.Connector != nil {
		t.Fatal("connector and operator commands shared an identity", v.Summary)
	}
	second := mustDeliver(t, e, other, intakeStart, "started")
	if first.RunID == second.RunID {
		t.Fatal("start IDs shared across sources")
	}
	thirdStart, thirdCallback := intakeStart, intakeCallback
	thirdStart.DeliveryID, thirdCallback.ParentID = "two", "two"
	third := mustDeliver(t, e, route, thirdStart, "started")
	mustDeliver(t, e, route, thirdCallback, "delivered")
	mustDeliver(t, e, other, intakeCallback, "delivered")
	v, _, err := e.Snapshot(first.RunID, 0)
	if err != nil || v.Connector == nil || v.Connector.Callback == nil || !sameRoute(*v.Connector, route) {
		t.Fatal(v.Connector, err)
	}
	v.Connector.Source, v.Connector.Callback.Key = "wrong", "snapshot"
	for _, summary := range e.List() {
		if summary.ID == first.RunID {
			if summary.Connector == nil || summary.Connector.Callback == nil {
				t.Fatal("list lost connector metadata")
			}
			summary.Connector.Callback.Key = "list"
		}
	}
	changed := route
	changed.Callback = &connector.Callback{Event: "acknowledged", Signal: "received", Key: "different"}
	for _, event := range []connector.Event{intakeStart, intakeCallback} {
		if _, err := e.Deliver(changed, event); !errors.Is(err, ErrConflict) {
			t.Fatal("changed grant did not conflict", err)
		}
	}
	original := intakeRoute()
	route.Callback.Key = "caller"
	mustDeliver(t, e, original, intakeCallback, "delivered")
	if err := root.Remove("workflows/flow.json"); err != nil {
		t.Fatal(err)
	}
	e, err = open(root, e.now)
	if err != nil {
		t.Fatal(err)
	}
	start, callback := intakeStart, intakeCallback
	start.Payload = jsontext.Value(`{ "n":9007199254740993, "priority":"high" }`)
	callback.Payload = jsontext.Value(`{ "n":9007199254740993, "private":"private-data" }`)
	if s := mustDeliver(t, e, original, start, "duplicate"); s.RunID != first.RunID {
		t.Fatal(s)
	}
	if c := mustDeliver(t, e, original, callback, "duplicate"); c.RunID != first.RunID {
		t.Fatal(c)
	}
	for _, event := range []connector.Event{start, callback} {
		event.Payload = bytes.Replace(event.Payload, []byte("9007199254740993"), []byte("9007199254740992"), 1)
		if _, err := e.Deliver(original, event); !errors.Is(err, ErrConflict) {
			t.Fatal("rounded retry fingerprint", err)
		}
	}
	for _, id := range []string{first.RunID, second.RunID, third.RunID} {
		outcome(t, e, id, "yes")
	}
}

func TestConnectorReplayRejectsForgedMetadata(t *testing.T) {
	now := deadline.Add(-time.Hour)
	root, e := signalEngine(t, &now)
	workflow(t, e, "wait", deadline)
	route := intakeRoute()
	id := mustDeliver(t, e, route, intakeStart, "started").RunID
	mustDeliver(t, e, route, intakeCallback, "delivered")
	logs, err := store.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	var created creation
	var slept, received change
	for i, dst := range []any{&created, &slept, &received} {
		if err := json.Unmarshal(logs[id][i].Payload, dst); err != nil {
			t.Fatal(err)
		}
	}
	for name, alter := range map[string]func(*creation){
		"forged actor": func(c *creation) { c.Actor = operator },
		"forged route field": func(c *creation) {
			c.Connector = bytes.Replace(c.Connector, []byte(`"adapter":"generic"`), []byte(`"adapter":"generic","unknown":true`), 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, _ := setup(t)
			c := created
			alter(&c)
			c.Digest, err = digest(string(c.Connector), c.Input)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Append(root, id, nil, "run.created", c); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(root); !errors.Is(err, errInvalidConnectorSnapshot) {
				t.Fatal("accepted forged connector metadata", err)
			}
		})
	}
	for name, alter := range map[string]func(*change){
		"operator-authored": func(c *change) { c.Signal.Actor = operator },
		"wrong source":      func(c *change) { c.Signal.Actor = "connector:other" },
		"wrong parent":      func(c *change) { c.Signal.ParentID = "foreign" },
		"wrong event":       func(c *change) { c.Signal.Event = "updated" },
		"wrong key":         func(c *change) { c.Signal.Key = "different" },
	} {
		t.Run(name, func(t *testing.T) {
			root, _ := setup(t)
			first, err := store.Append(root, id, nil, "run.created", created)
			if err != nil {
				t.Fatal(err)
			}
			next, err := store.Append(root, id, []store.Event{first}, "task.transition", slept)
			if err != nil {
				t.Fatal(err)
			}
			forged, signal := received, *received.Signal
			forged.Signal = &signal
			alter(&forged)
			if _, err := store.Append(root, id, []store.Event{first, next}, "task.transition", forged); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(root); !errors.Is(err, ErrConflict) {
				t.Fatal("accepted forged receipt", err)
			}
		})
	}
}
