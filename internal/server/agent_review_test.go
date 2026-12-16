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

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/home"
)

func TestAgentReviewAPI(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "restricted")
	const marker = "private review feedback"
	const first = "private first draft"
	const final = "revised answer"
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/models":
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
		case r.Method == "POST" && r.URL.Path == "/v1/responses":
			calls.Add(1)
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			answer := first
			if strings.Contains(string(data), marker) {
				if !strings.Contains(string(data), first) || !strings.Contains(string(data), "not accepted") {
					t.Error("revision request lacks its original draft and outcome")
				}
				answer = final
			}
			fmt.Fprintf(w, `{"id":"resp_1","model":"demo","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`,
				fmt.Sprintf(`{"final":%q}`, answer))
		default:
			t.Error("unexpected provider request")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer provider.Close()
	root := effectHome(t, provider.URL)
	for name, data := range map[string]string{
		"workflows/draft.json": `{"version":1,"id":"draft","start":"write","steps":[{"id":"write","type":"agent","account":"lab","model":"demo","prompt":"Draft an answer","tools":["calculate"],"maxTurns":2,"reviewFinal":true,"next":"done"},{"id":"done","type":"end"}]}`,
		"models.json":          fmt.Sprintf(`{"profile":"local","accounts":{"lab":{"mode":"local","url":"%s/v1","models":["demo"],"pii_patterns":["synthetic-block-marker"]}}}`, provider.URL),
	} {
		if err := home.Atomic(root, name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	h, _, err := newHandler(t.Context(), root, host, "operator")
	if err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	call := func(method, path, body, from string, bearer bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+"/api/"+path, strings.NewReader(body))
		if from != "" {
			r.Header.Set("Origin", from)
		}
		if bearer {
			r.Header.Set("Authorization", "Bearer operator")
		} else if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: status %d, want %d", method, path, w.Code, want)
		}
		if want >= 400 && strings.Contains(w.Body.String(), marker) {
			t.Fatal("review error leaked feedback")
		}
		return w
	}
	readView := func(w *httptest.ResponseRecorder) engine.View {
		t.Helper()
		var v engine.View
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal("invalid review response")
		}
		return v
	}
	var accounts []struct {
		Binding string `json:"binding"`
	}
	if err := json.Unmarshal(call("GET", "models", "", "", true, 200).Body.Bytes(), &accounts); err != nil || len(accounts) != 1 || accounts[0].Binding == "" {
		t.Fatal("missing model binding")
	}
	start := func(command string) engine.View {
		t.Helper()
		return readView(call("POST", "runs", fmt.Sprintf(`{"planId":"draft","input":{},"commandId":%q}`, command), "", true, 200))
	}
	authorize := func(v engine.View, command string) engine.View {
		t.Helper()
		if v.Task.Phase != "model" || v.Task.Model == nil {
			t.Fatal("missing model preview")
		}
		body := fmt.Sprintf(`{"taskId":%q,"seq":%d,"binding":%q,"maxTurns":2,"commandId":%q}`,
			v.Task.ID, v.Task.Model.Seq, accounts[0].Binding, command)
		return readView(call("POST", "runs/"+v.ID+"/model", body, "", true, 200))
	}
	checkDraft := func(v engine.View, text string) {
		t.Helper()
		if v.Task.Phase != "answer" || v.Task.Output != nil || v.Task.Model == nil || v.Task.Model.Agent == nil || v.Task.Model.Agent.Draft != text {
			t.Fatal("answer was not held for review")
		}
	}
	v := authorize(start("begin"), "authorize")
	checkDraft(v, first)
	path := "runs/" + v.ID + "/agent-review"
	prefix := fmt.Sprintf(`{"taskId":%q,"seq":%d,"commandId":"private-command"`, v.Task.ID, v.Task.Model.Seq)
	feedback := marker + strings.Repeat("x", agent.MaxFeedbackBytes-len(marker))
	// Any valid JSON representation at the byte cap must fit the HTTP envelope.
	revise := prefix + `,"decision":"revise","feedback":"` + marker + strings.Repeat(`\u0078`, agent.MaxFeedbackBytes-len(marker)) + `"}`
	call("POST", path, revise, "", false, 401)
	cookie = call("POST", "login", `{"code":"operator"}`, origin, false, 204).Result().Cookies()[0]
	call("POST", path, revise, "", false, 403)
	call("POST", path, revise, "https://example.org", false, 403)

	bad := []string{
		`,"decision":"revise"}`,
		`,"decision":"revise","feedback":"  \t\u2003"}`,
		`,"decision":"revise","feedback":"` + marker + `\u0000"}`,
		`,"decision":"revise","feedback":"` + marker + "\xff" + `"}`,
		`,"decision":"revise","feedback":"` + feedback + `x"}`,
		`,"decision":"revise","feedback":false}`,
		`,"decision":"accept","feedback":"` + marker + `"}`,
		`,"decision":"reject","feedback":"` + marker + `"}`,
		`,"decision":"approve"}`,
		`,"decision":"revise","feedback":"` + marker + `","actor":"operator"}`,
	}
	for _, suffix := range bad {
		call("POST", path, prefix+suffix, "", true, 400)
	}
	call("POST", path, strings.Repeat(" ", 17<<10), "", true, 413)
	if calls.Load() != 1 {
		t.Fatal("invalid review triggered inference")
	}

	for _, bearer := range []bool{false, true} {
		next := readView(call("POST", path, revise, origin, bearer, 200))
		m := next.Task.Model
		if next.Task.Phase != "model" || m == nil || m.Seq <= v.Task.Model.Seq || m.Binding != accounts[0].Binding || m.Agent == nil || m.Agent.Turn != 2 || calls.Load() != 1 {
			t.Fatal("revision did not wait for fresh bound authorization")
		}
		history := m.Agent.History
		if len(history) != 1 || history[0].Feedback != feedback || history[0].Input != first || history[0].Result != "not accepted" {
			t.Fatal("revision did not preserve exact feedback and draft")
		}
	}
	call("POST", path, strings.Replace(revise, marker, "changed", 1), "", true, 409)
	v = authorize(readView(call("GET", "runs/"+v.ID, "", "", true, 200)), "authorize-revision")
	checkDraft(v, final)
	prefix = fmt.Sprintf(`{"taskId":%q,"seq":%d,"commandId":"final-choice"`, v.Task.ID, v.Task.Model.Seq)
	call("POST", path, prefix+`,"decision":"revise","feedback":"again"}`, "", true, 409)
	v = readView(call("POST", path, prefix+`,"decision":"accept"}`, "", true, 200))
	if calls.Load() != 2 || v.Status != "completed" || v.Task.Output == nil || *v.Task.Output != final {
		t.Fatal("accepted draft did not become task output")
	}
	v = authorize(start("begin-reject"), "authorize-reject")
	checkDraft(v, first)
	body := fmt.Sprintf(`{"taskId":%q,"seq":%d,"decision":"reject","commandId":"reject"}`, v.Task.ID, v.Task.Model.Seq)
	v = readView(call("POST", "runs/"+v.ID+"/agent-review", body, "", true, 200))
	if v.Task.State != "rejected" || v.Task.Output != nil || calls.Load() != 3 {
		t.Fatal("rejection did not terminate without publishing the draft")
	}

	data, err := root.ReadFile("audit.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	audit := string(data)
	for _, private := range []string{marker, first, final, "private-command", "operator", v.ID} {
		if strings.Contains(audit, private) {
			t.Fatal("audit leaked private review data")
		}
	}
	for status, want := range map[int]int{0: len(bad) + 7, 400: len(bad), 413: 1, 200: 4, 409: 2} {
		label := fmt.Sprintf(`"action":"run.agent.review","status":%d,`, status)
		if got := strings.Count(audit, label); got != want {
			t.Errorf("review audit records with status %d: got %d, want %d", status, got, want)
		}
	}
}
