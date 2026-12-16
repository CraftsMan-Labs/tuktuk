package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
)

// Sign independently of the registry and CLI, just as a bridge would.
func bridgePost(h http.Handler, source, key, body string) *httptest.ResponseRecorder {
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(key))
	fmt.Fprintf(mac, "v1\n%s\n%s\n%s", source, ts, body)
	r := httptest.NewRequest("POST", "/hooks/"+source, strings.NewReader(body))
	r.Host = host
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-TukTuk-Timestamp", ts)
	r.Header.Set("X-TukTuk-Signature", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestSignedCaseLifecycle(t *testing.T) {
	const doc = `{"version":1,"id":"cases","start":"route","steps":[
	{"id":"route","type":"branch","field":"priority","equals":"high","onTrue":"notify","onFalse":"end"},
	{"id":"notify","type":"effect","action":"notify","body":{"queue":"support"},"next":"ack"},
	{"id":"ack","type":"signal","signal":"confirmed","key":"order","onSignal":"end"},{"id":"end","type":"end"}]}`
	const start = `{"version":1,"event":"case_updated","deliveryId":"d1","payload":{"caseId":"case99","priority":"high","number":9007199254740993}}`
	const reordered = `{"deliveryId":"d1", "version":1,"payload":{"number":9007199254740993,"priority":"high","caseId":"case99"},"event":"case_updated"}`
	const callback = `{"version":1,"event":"case_ack","deliveryId":"cb1","parentId":"d1","payload":{"receipt":"private-receipt"}}`
	const grant = `{"crm":{"secret":"%x","adapter":"salesforce","event":"case_updated","planId":"cases","callback":{"event":"case_ack","signal":"confirmed","key":"order"}}}`
	key, newKey := home.Token(16), home.Token(16)
	writes := make(chan string, 2)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		select {
		case writes <- string(body):
		default:
			t.Error("unexpected repeated dispatch")
		}
		w.WriteHeader(204)
	}))
	defer receiver.Close()
	root := effectHome(t, receiver.URL)
	put := func(name, content string) {
		t.Helper()
		if err := home.Atomic(root, name, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	put("workflows/cases.json", doc)
	put("connectors.json", fmt.Sprintf(grant, key))
	put("effects.json", fmt.Sprintf(`{"notify":{"url":%q,"strategy":"manual","gate":{"version":"v1","allowEdit":false,"hooks":[{"type":"review"}]}}}`, receiver.URL+"/notify"))
	open := func() (http.Handler, *engine.Engine) {
		t.Helper()
		h, e, err := newHandler(t.Context(), root, host, home.Token(32))
		if err != nil {
			t.Fatal(err)
		}
		return h, e
	}
	h, e := open()
	post := func(k, b string, want int) engine.Delivery {
		t.Helper()
		w := bridgePost(h, "crm", k, b)
		if w.Code != want {
			t.Errorf("got HTTP %d, want %d: %s", w.Code, want, w.Body)
			return engine.Delivery{}
		}
		var out engine.Delivery
		if want == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &out, json.RejectUnknownMembers(true)); err != nil || out.RunID == "" {
				t.Errorf("unexpected bridge response: %v %s", err, w.Body)
			}
		}
		return out
	}
	post(newKey, start, 401)
	if len(e.List()) != 0 {
		t.Fatal("unauthenticated start")
	}
	const n = 8
	var wg sync.WaitGroup
	results := make(chan engine.Delivery, n)
	for i := range n {
		wg.Go(func() { results <- post(key, []string{start, reordered}[i%2], 200) })
	}
	wg.Wait()
	close(results)
	runs := e.List()
	if len(runs) != 1 {
		t.Fatalf("%d runs for one delivery", len(runs))
	}
	id := runs[0].ID
	counts := map[string]int{}
	for out := range results {
		if out.RunID != id {
			t.Fatal(out)
		}
		counts[out.Result]++
	}
	if counts["started"] != 1 || counts["duplicate"] != n-1 {
		t.Fatal(counts)
	}
	post(key, strings.Replace(start, "9007199254740993", "9007199254740992", 1), 409)
	// Another source with identical routing cannot address this delivery.
	put("connectors.json", strings.Replace(fmt.Sprintf(grant, key), `"crm"`, `"other"`, 1))
	if w := bridgePost(h, "other", key, callback); w.Code != http.StatusNotFound {
		t.Fatalf("other source targeted original parent: HTTP %d", w.Code)
	}
	// Reconfiguring the same name cannot retarget an existing callback.
	put("connectors.json", strings.Replace(fmt.Sprintf(grant, key), `"order"`, `"other"`, 1))
	post(key, start, 409)
	post(key, callback, 409)
	post(key, strings.Replace(start, `"d1"`, `"d2"`, 1), 403)
	put("connectors.json", fmt.Sprintf(grant, key))
	if out := post(key, callback, 200); out.RunID != id || out.Result != "delivered" {
		t.Fatal(out)
	}
	put("connectors.json", fmt.Sprintf(grant, newKey))
	post(key, start, 401)
	post(key, callback, 401)
	h, e = open()
	for _, body := range []string{reordered, callback} {
		if out := post(newKey, body, 200); out.RunID != id || out.Result != "duplicate" {
			t.Fatal(out)
		}
	}
	v, _, err := e.Snapshot(id, 0)
	if err != nil || v.Task.Review == nil || len(writes) != 0 {
		t.Fatal("callback released a gated effect", v.Task, err)
	}
	r := v.Task.Review
	v, err = e.Review("local-operator", id, engine.ReviewRequest{TaskID: id, StepID: r.StepID, ApprovalSeq: r.ApprovalSeq, Digest: r.Digest, PolicyDigest: r.PolicyDigest, CommandID: "approve", Decision: "approve"})
	if err != nil || v.Status != "completed" || len(writes) != 1 {
		t.Fatal(v.Task, err, len(writes))
	}
	if got := <-writes; got != `{"queue":"support"}` {
		t.Fatal("external data escaped into effect", got)
	}
	h, e = open()
	if out := post(newKey, callback, 200); out.Result != "duplicate" {
		t.Fatal(out)
	}
	post(newKey, strings.Replace(callback, "private-receipt", "changed", 1), 409)
	post(newKey, strings.Replace(callback, "cb1", "cb2", 1), 409)
	if err := root.Remove("connectors.json"); err != nil {
		t.Fatal(err)
	}
	post(newKey, start, 401)
	v, _, err = e.Snapshot(id, 0)
	if err != nil || len(writes) != 0 {
		t.Fatal(err, len(writes))
	}
	data, err := json.Marshal(v)
	if err != nil || strings.Contains(string(data), "private-receipt") || !strings.Contains(string(data), "connector:crm") {
		t.Fatalf("bad callback projection: %v", err)
	}
	log, err := root.ReadFile("runs/" + id + "/events.jsonl")
	if err != nil || strings.Contains(string(log), fmt.Sprintf("%x", key)) || strings.Contains(string(log), fmt.Sprintf("%x", newKey)) {
		t.Fatal("source key persisted", err)
	}
}

// A receiver can retry the delivery and call back before its own POST
// returns. Waiting for the original drain here would deadlock until timeout.
func TestConnectorCallbackDuringDispatch(t *testing.T) {
	const start = `{"version":1,"event":"opened","deliveryId":"issue1","payload":{"action":"opened","issueNumber":7,"repository":"test/repo"}}`
	const ack = `{"version":1,"event":"accepted","deliveryId":"ack1","parentId":"issue1","payload":{"ok":true}}`
	const route = `{"repo":{"secret":"%x","adapter":"github","event":"opened","planId":"notify","callback":{"event":"accepted","signal":"ready","key":"case"}}}`
	const plan = `{"version":1,"id":"notify","start":"send","steps":[
	{"id":"send","type":"effect","action":"notify","body":{"request":"subscribe"},"next":"wait"},
	{"id":"wait","type":"signal","signal":"ready","key":"case","onSignal":"done"},{"id":"done","type":"end"}]}`
	key := home.Token(16)
	var handler http.Handler
	receiver := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, item := range []struct{ body, result string }{{start, "duplicate"}, {ack, "delivered"}} {
			response := bridgePost(handler, "repo", key, item.body)
			var out engine.Delivery
			if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &out) != nil || out.Result != item.result {
				t.Errorf("expected %s during dispatch: %d %s", item.result, response.Code, response.Body)
			}
		}
		w.WriteHeader(204)
	}))
	root := effectHome(t, "http://"+receiver.Listener.Addr().String())
	if err := home.Atomic(root, "workflows/notify.json", []byte(plan)); err != nil {
		t.Fatal(err)
	}
	if err := home.Atomic(root, "connectors.json", fmt.Appendf(nil, route, key)); err != nil {
		t.Fatal(err)
	}
	handler, e, err := newHandler(t.Context(), root, host, home.Token(32))
	if err != nil {
		t.Fatal(err)
	}
	receiver.Start()
	defer receiver.Close()
	response := bridgePost(handler, "repo", key, start)
	if runs := e.List(); response.Code != 200 || len(runs) != 1 || runs[0].Status != "completed" {
		t.Fatalf("callback failed to settle: %d %s %+v", response.Code, response.Body, runs)
	}
}
