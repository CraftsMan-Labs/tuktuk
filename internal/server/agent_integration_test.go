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

func TestAgentBudgetConsentAndReplay(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "restricted")
	var calls atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || r.URL.Path != "/v1/responses" || r.Method != "POST" || strings.Contains(string(body), "private-field") {
			t.Error("unexpected provider request")
		}
		reply := `{"tool":"calculate","input":"123*37"}`
		if calls.Add(1) == 2 {
			if !strings.Contains(string(body), "4551") {
				t.Error("second prompt lacks the computed observation")
			}
			reply = `{"final":"The result is 4551"}`
		}
		fmt.Fprintf(w, `{"id":"resp_1","model":"demo","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, reply)
	}))
	defer receiver.Close()
	root := effectHome(t, receiver.URL)
	for name, data := range map[string]string{
		"workflows/math.json": `{"version":1,"id":"math","start":"solve","steps":[{"id":"solve","type":"agent","account":"lab","model":"demo","prompt":"Multiply 123 by 37","tools":["calculate"],"maxTurns":3,"next":"done"},{"id":"done","type":"end"}]}`,
		"models.json":         fmt.Sprintf(`{"profile":"local","accounts":{"lab":{"mode":"local","url":"%s/v1","models":["demo"],"pii_patterns":["private-field"]}}}`, receiver.URL),
	} {
		if err := home.Atomic(root, name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	open := func() http.Handler {
		h, _, err := newHandler(t.Context(), root, host, "operator")
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := open()
	call := func(path, body string, dst any) {
		t.Helper()
		method := "POST"
		if body == "" {
			method = "GET"
		}
		r := httptest.NewRequest(method, origin+"/api/"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer operator")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if dst == nil && (w.Code == 400 || w.Code == 409) {
			return
		}
		if dst == nil || w.Code != 200 || json.Unmarshal(w.Body.Bytes(), dst) != nil {
			t.Fatal(path, w.Code, w.Body)
		}
	}
	var v engine.View
	call("runs", `{"planId":"math","input":{"private-field":true},"commandId":"start"}`, &v)
	var accounts []struct {
		Binding string `json:"binding"`
	}
	call("models", "", &accounts)
	if len(accounts) != 1 || v.Tasks[0].Model == nil || v.Tasks[0].Model.Agent == nil {
		t.Fatal("missing agent preview")
	}
	path := "runs/" + v.ID + "/model"
	cmd := fmt.Sprintf(`{"taskId":%q,"seq":%d,"binding":%q,"commandId":"authorize"`, v.ID, v.Tasks[0].Model.Seq, accounts[0].Binding)
	call(path, cmd+`}`, nil)
	call(path, cmd+`,"maxTurns":4}`, nil)
	if calls.Load() != 0 {
		t.Fatal("inference without exact budget consent")
	}
	for range 2 {
		var result engine.View
		call(path, cmd+`,"maxTurns":3}`, &result)
		data, err := json.Marshal(result.Tasks)
		if err != nil || calls.Load() != 2 || result.Status != "completed" || !strings.Contains(string(data), `"output":"The result is 4551"`) {
			t.Fatal(result.Tasks, calls.Load(), err)
		}
		h = open()
	}
}
