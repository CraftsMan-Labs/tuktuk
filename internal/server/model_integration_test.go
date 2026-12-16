package server

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
)

// A bridge may start a child agent, but cannot spend the operator's grant.
// The sibling's completed tool must not repeat while the agent waits or resumes.
func TestBridgeChildModelRecovery(t *testing.T) {
	t.Run("authorized", func(t *testing.T) { bridgeChildModel(t, false) })
	t.Run("restricted after restart", func(t *testing.T) { bridgeChildModel(t, true) })
}

func bridgeChildModel(t *testing.T, restrict bool) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	const workflow = `{"version":1,"id":"dispatch","start":"split","steps":[
	{"id":"split","type":"parallel","children":["send","draft"],"join":"allSettled","next":"done"},
	{"id":"send","type":"effect","action":"notify","body":{"synthetic":true},"next":"sent"},
	{"id":"draft","type":"model","account":"lab","model":"demo","prompt":"Say hello","next":"written"},
	{"id":"sent","type":"end"},{"id":"written","type":"end"},{"id":"done","type":"end"}]}`
	const event = `{"version":1,"event":"create","deliveryId":"job1","payload":{"prompt":"untrusted-data"}}`
	var tools, discoveries, calls atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("operator credentials forwarded")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /notify":
			tools.Add(1)
			w.WriteHeader(204)
		case "GET /v1/models":
			discoveries.Add(1)
			io.WriteString(w, `{"object":"list","data":[{"id":"demo"},{"id":"hidden"}]}`)
		case "POST /v1/responses":
			calls.Add(1)
			data, err := io.ReadAll(r.Body)
			if err != nil || strings.Contains(string(data), "untrusted-data") || !strings.Contains(string(data), "Say hello") {
				t.Error("model request did not isolate the pinned prompt")
			}
			io.WriteString(w, `{"id":"resp_1","model":"demo","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Synthetic greeting"}]}]}`)
		default:
			t.Errorf("unexpected provider operation: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer receiver.Close()
	root := effectHome(t, receiver.URL)
	key, secret := home.Token(16), home.Token(32)
	for name, data := range map[string]string{
		"workflows/dispatch.json": workflow,
		"connectors.json":         fmt.Sprintf(`{"test":{"secret":"%x","adapter":"generic","event":"create","planId":"dispatch"}}`, key),
		"models.json":             fmt.Sprintf(`{"profile":"local","accounts":{"lab":{"mode":"local","url":"%s/v1","models":["demo"]}}}`, receiver.URL),
	} {
		if err := home.Atomic(root, name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	open := func() http.Handler {
		h, _, err := newHandler(t.Context(), root, host, secret)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := open()
	start := bridgePost(h, "test", key, event)
	var ack engine.Delivery
	if start.Code != 200 || json.Unmarshal(start.Body.Bytes(), &ack) != nil || ack.Result != "started" {
		t.Fatal(start.Code, start.Body)
	}
	path := "/api/runs/" + ack.RunID
	call := func(method, url, body string, dst any) {
		t.Helper()
		r := httptest.NewRequest(method, origin+url, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), dst) != nil {
			t.Fatal(url, w.Code, w.Body)
		}
	}
	if restrict {
		t.Setenv("TUKTUK_PROFILE", "restricted")
		config := fmt.Sprintf(`{"profile":"local","accounts":{"lab":{"mode":"local","url":"%s/v1","models":["demo"],"pii_patterns":["hello"]}}}`, receiver.URL)
		if err := home.Atomic(root, "models.json", []byte(config)); err != nil {
			t.Fatal(err)
		}
	}
	h = open()
	var preview engine.View
	call("GET", path, "", &preview)
	if tools.Load() != 1 || discoveries.Load() != 0 || calls.Load() != 0 || len(preview.Tasks) != 3 || preview.Tasks[2].Model == nil {
		t.Fatal("unexpected pre-authorization activity or missing task", preview.Tasks)
	}
	var accounts []struct {
		Binding string   `json:"binding"`
		Models  []string `json:"models"`
	}
	call("GET", "/api/models", "", &accounts)
	if len(accounts) != 1 || accounts[0].Binding == "" || len(accounts[0].Models) != 1 || accounts[0].Models[0] != "demo" {
		t.Fatal("invalid catalog", accounts)
	}
	child := preview.Tasks[2]
	body := fmt.Sprintf(`{"taskId":%q,"seq":%d,"binding":%q,"commandId":"authorize"}`, child.ID, child.Model.Seq, accounts[0].Binding)
	var completed engine.View
	call("POST", path+"/model", body, &completed)
	if restrict {
		h = open()
		var paused engine.View
		call("GET", path, "", &paused)
		data, err := json.Marshal(paused.Tasks)
		if err != nil || !strings.Contains(string(data), "Input inspection blocked") || calls.Load() != 0 || tools.Load() != 1 {
			t.Fatal("inspection did not survive replay or repeated work", paused.Tasks, err)
		}
		return
	}
	if completed.Status != "completed" {
		t.Fatal(completed.Tasks)
	}
	h = open()
	var replay engine.View
	call("GET", path, "", &replay)
	data, err := json.Marshal(replay.Tasks)
	if err != nil || replay.Status != "completed" || !strings.Contains(string(data), `"output":"Synthetic greeting"`) || tools.Load() != 1 || calls.Load() != 1 {
		t.Fatal("recovery lost output or repeated work", replay.Tasks, err, tools.Load(), calls.Load())
	}
}
