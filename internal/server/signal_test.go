package server

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
)

func TestSignalAPI(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	secret := home.Token(32)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	handler, _, err := newHandler(ctx, root, host, secret)
	if err != nil {
		t.Fatal(err)
	}
	const workflow = `{"version":1,"id":"wait","start":"hold","steps":[{"id":"hold","type":"signal","signal":"release","key":"job","onSignal":"end"},{"id":"end","type":"end"}]}`
	if err := home.Atomic(root, "workflows/wait.json", []byte(workflow)); err != nil {
		t.Fatal(err)
	}
	const marker = "synthetic-private-signal-value"
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }
	call := func(want int, method, path, body string, headers ...func(*http.Request)) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+"/api/"+path, strings.NewReader(body))
		for _, set := range headers {
			set(r)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), marker) {
			t.Fatalf("%s: leaked the signal value", path)
		}
		if w.Code != want || w.Header().Get("Content-Security-Policy") == "" {
			t.Fatalf("%s: status %d, want %d: %s", path, w.Code, want, w.Body)
		}
		return w
	}
	start := call(200, "POST", "runs", `{"planId":"wait","commandId":"start","input":{}}`, bearer)
	var run engine.View
	if err := json.Unmarshal(start.Body.Bytes(), &run); err != nil || run.Task.State != "sleeping" {
		t.Fatalf("waiting run: %s, %v", start.Body, err)
	}
	path := "runs/" + run.ID
	endpoint := path + "/signals"
	const n = 64 << 10
	value := `{"data":"` + marker + strings.Repeat("x", n-len(`{"data":""}`)-len(marker)) + `"}`
	request := func(taskID, key, commandID, rawValue string) string {
		return fmt.Sprintf(`{"taskId":%q,"signal":"release","key":%q,"version":1,"value":%s,"commandId":%q}`, taskID, key, rawValue, commandID)
	}
	delivery := request(run.ID, "job", "deliver", value)

	call(401, "POST", endpoint, delivery)
	local := func(r *http.Request) { r.Header.Set("Origin", origin) }
	call(401, "POST", endpoint, delivery, local, func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "tuktuk", Value: "invalid"})
	})
	login := call(204, "POST", "login", `{"code":"`+secret+`"}`, local)
	cookie := login.Result().Cookies()[0]
	call(403, "POST", endpoint, delivery, local, func(r *http.Request) { r.AddCookie(cookie) })
	call(403, "POST", endpoint, delivery, bearer, func(r *http.Request) { r.Header.Set("Origin", "https://example.org") })
	call(403, "POST", endpoint, delivery, bearer, func(r *http.Request) { r.Host = "example.org" })

	otherID := "ffffffffffffffffffffffffffffffff"
	call(404, "POST", "runs/"+otherID+"/signals", request(otherID, "job", "deliver", `{}`), bearer)
	call(400, "POST", endpoint, request(otherID, "job", "deliver", `{}`), bearer)
	call(409, "POST", endpoint, request(run.ID, "unknown", "deliver", `{}`), bearer)
	for _, raw := range []string{
		request(run.ID, "job", "deliver", `[]`),
		request(run.ID, "job", "deliver", `null`),
		strings.Replace(request(run.ID, "job", "deliver", `{}`), `"version":1`, `"version":2`, 1),
		strings.Replace(request(run.ID, "job", "deliver", `{}`), `,"commandId":`, `,"actor":"admin","commandId":`, 1),
		strings.Replace(request(run.ID, "job", "deliver", `{}`), `,"commandId":"deliver"`, ``, 1),
		request(run.ID, "job", "deliver", strings.Replace(value, marker, marker+"x", 1)),
	} {
		call(400, "POST", endpoint, raw, bearer)
	}

	const maxEnvelope = n + 2048
	fullEnvelope := delivery + strings.Repeat(" ", maxEnvelope-len(delivery))
	call(413, "POST", endpoint, fullEnvelope+" ", bearer)
	if got := call(200, "GET", path, "", bearer).Body.String(); got != start.Body.String() {
		t.Fatal("a rejected request changed the run")
	}

	checkResult := func(w *httptest.ResponseRecorder, want string) {
		t.Helper()
		var result struct {
			Result string      `json:"result"`
			Run    engine.View `json:"run"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result, json.RejectUnknownMembers(true)); err != nil ||
			result.Result != want || result.Run.ID != run.ID || result.Run.Status != "completed" || len(result.Run.Events) != 5 {
			t.Fatalf("want %s result for completed run %s: %s, %v", want, run.ID, w.Body, err)
		}
	}
	checkResult(call(200, "POST", endpoint, fullEnvelope, bearer), "delivered")
	tail := call(200, "GET", path+"/events?after=2", "", bearer).Body.String()
	if !strings.HasPrefix(tail, "id: 3\n") || !strings.Contains(tail, `"kind":"signal.received"`) ||
		!strings.Contains(tail, `"digest":`) || strings.Contains(tail, `"value":`) {
		t.Fatal(tail)
	}

	cancel()
	secret = home.Token(32)
	handler, _, err = newHandler(t.Context(), root, host, secret)
	if err != nil {
		t.Fatal(err)
	}
	checkResult(call(200, "POST", endpoint, delivery, bearer), "duplicate")
	call(409, "POST", endpoint, request(run.ID, "job", "deliver", `{}`), bearer)
	call(409, "POST", endpoint, request(run.ID, "job", "another-command", value), bearer)
}
