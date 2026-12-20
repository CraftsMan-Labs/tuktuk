package server

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
)

const host = "127.0.0.1:12345"
const origin = "http://" + host
const workflow = `{"version":1,"id":"review","start":"gate","steps":[{"id":"gate","type":"approval","prompt":"Proceed?","onApprove":"end"},{"id":"end","type":"end"}]}`

func TestLocalAPI(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	secret := home.Token(32)
	const legacyID = "00000000000000000000000000000000"
	legacy, err := os.ReadFile("../engine/testdata/approve.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if err := home.Dir(root, "runs/"+legacyID); err != nil {
		t.Fatal(err)
	}
	if err := home.Atomic(root, "runs/"+legacyID+"/events.jsonl", legacy); err != nil {
		t.Fatal(err)
	}
	handler, _, err := newHandler(t.Context(), root, host, secret)
	if err != nil {
		t.Fatal(err)
	}
	if err := home.Atomic(root, "workflows/review.json", []byte(workflow)); err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	call := func(code int, path, body, from string, bearer bool) *httptest.ResponseRecorder {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		r := httptest.NewRequest(method, origin+"/api/"+path, strings.NewReader(body))
		if from != "" {
			r.Header.Set("Origin", from)
		}
		if bearer {
			r.Header.Set("Authorization", "Bearer "+secret)
		} else if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s: %d, want %d: %s", path, w.Code, code, w.Body.String())
		}
		return w
	}
	call(401, "plans", "", "", false)
	call(401, "ui/widgets", "", "", false)
	call(401, "ui/layout", "", "", false)
	call(401, "login", `{"code":"bad"}`, origin, false)
	login := `{"code":"` + secret + `"}`
	call(403, "login", login, "", false)
	call(403, "login", login, "http://example.org", false)
	w := call(204, "login", login, origin, false)
	cookie = w.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.Value == secret || cookie.SameSite != http.SameSiteStrictMode || w.Header().Get("Content-Security-Policy") == "" || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("browser boundary")
	}
	call(403, "plugins/notes/enable", "{}", origin, false)
	call(403, "plugins/notes/export", "", "", false)
	call(403, "plugins/import", "{}", origin, false)
	call(403, "plugins/cards", "", "", false)
	call(403, "plugins/builtins", "", "", false)
	call(403, "plugins/builtins/memory/run", `{"op":"open"}`, origin, false)
	call(403, "plugins/builtins/memory/permission", `{"permission":"memory:scoped","enabled":true}`, origin, false)
	call(403, "plugins/notes/preview", "", "", false)
	call(403, "plugins/preview", "archive", origin, false)
	for _, action := range []string{"disable", "remove", "update"} {
		call(403, "plugins/notes/"+action, "{}", origin, false)
	}
	badHost := httptest.NewRequest("GET", "http://example.org/api/plans", nil)
	badHost.AddCookie(cookie)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, badHost)
	if w.Code != 403 {
		t.Fatal("host not checked")
	}
	if got := call(200, "plans", "", "", false).Body.String(); got != `["review"]` {
		t.Fatal(got)
	}
	start := `{"planId":"review","commandId":"key","input":{}}`
	call(403, "runs", start, "", false)
	call(403, "runs", start, "https://example.org", false)
	call(413, "runs", strings.Repeat("x", 70<<10), origin, false)
	call(400, "runs", `{"planId":"review","commandId":"key","input":{},"actor":"admin"}`, origin, false)
	created := call(200, "runs", start, origin, false).Body.String()
	var v engine.View
	if err := json.Unmarshal([]byte(created), &v); err != nil || v.Status != "pending" ||
		v.Task.ID != v.ID || v.Task.State != "waiting" || v.Task.StepID != "gate" || v.Task.Phase != "approval" ||
		v.Approval == nil || *v.Approval != (engine.Approval{StepID: "gate", ApprovalSeq: 2, Prompt: "Proceed?"}) {
		t.Fatal(created, err)
	}
	var summary engine.View
	compact := call(200, "runs?summary=1", start, origin, false)
	if err := json.Unmarshal(compact.Body.Bytes(), &summary); err != nil || summary.ID != v.ID ||
		summary.LastSeq != 2 || len(summary.Events) != 0 || summary.Approval == nil || *summary.Approval != *v.Approval {
		t.Fatal("compact retry lost the pending review or included the history", compact.Body, err)
	}
	secret = home.Token(32)
	handler, _, err = newHandler(t.Context(), root, host, secret)
	if err != nil {
		t.Fatal(err)
	}
	call(401, "plans", "", "", false)
	if got := call(200, "runs", start, "", true).Body.String(); got != created {
		t.Error("retry created another run")
	}
	call(409, "runs", strings.Replace(start, "{}", `{"value":1}`, 1), "", true)
	path := "runs/" + v.ID + "/decision"
	d := `{"runId":"` + v.ID + `","stepId":"gate","approvalSeq":2,"decision":"approve","commandId":"decision"}`
	call(409, path, strings.Replace(d, "gate", "wrong", 1), "", true)
	if body := call(200, path, d, "", true).Body.String(); strings.Contains(body, `"approval":`) {
		t.Fatal(body)
	}
	call(409, path, d, "", true)
	tail := call(200, "runs/"+v.ID+"/events?after=2", "", "", true).Body.String()
	if !strings.HasPrefix(tail, "id: 3\n") || strings.Count(tail, `"type":"task.transition"`) != 2 ||
		!strings.Contains(tail, `"kind":"approval.decided"`) || !strings.Contains(tail, `"kind":"completed"`) ||
		strings.Contains(tail, "approval.requested") {
		t.Fatal(tail)
	}
	tail = call(200, "runs/"+legacyID+"/events?after=3", "", "", true).Body.String()
	if !strings.HasPrefix(tail, "id: 4\n") || strings.Count(tail, "run.completed") != 1 || strings.Contains(tail, "approval.requested") {
		t.Fatal(tail)
	}

	const parallel = `{"version":1,"id":"fork","start":"split","steps":[{"id":"split","type":"parallel","children":["a","b","c"],"join":"allSettled","next":"finish"},{"id":"a","type":"approval","prompt":"A?","onApprove":"a-end"},{"id":"b","type":"approval","prompt":"B?","onApprove":"b-end"},{"id":"c","type":"approval","prompt":"C?","onApprove":"c-end"},{"id":"a-end","type":"end"},{"id":"b-end","type":"end"},{"id":"c-end","type":"end"},{"id":"finish","type":"end"}]}`
	if err := home.Atomic(root, "workflows/fork.json", []byte(parallel)); err != nil {
		t.Fatal(err)
	}
	cookie = call(204, "login", `{"code":"`+secret+`"}`, origin, false).Result().Cookies()[0]
	parseView := func(w *httptest.ResponseRecorder) engine.View {
		t.Helper()
		var got engine.View
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	fork := parseView(call(200, "runs", `{"planId":"fork","commandId":"fork","input":{}}`, origin, false))
	if fork.Status != "pending" || fork.Approval != nil || len(fork.Tasks) != 4 || fork.Tasks[0].ID != fork.ID ||
		fork.Tasks[0].Phase != "join" || fork.Tasks[0].Join != "allSettled" || strings.Join(fork.Tasks[0].Children, ",") != "c-a,c-b,c-c" {
		t.Fatalf("invalid parallel view: %+v", fork)
	}
	path = "runs/" + fork.ID
	body := func(taskID, commandID string) string {
		return fmt.Sprintf(`{"taskId":%q,"commandId":%q}`, taskID, commandID)
	}
	decision := func(a *engine.Approval) string {
		return fmt.Sprintf(`{"runId":%q,"stepId":%q,"approvalSeq":%d,"decision":"approve","commandId":%q}`, fork.ID, a.StepID, a.ApprovalSeq, a.StepID+"-decision")
	}
	for i, want := range []string{"c-a", "c-b", "c-c"} {
		task := fork.Tasks[i+1]
		if task.ID != want || task.ParentID != fork.ID || task.Approval == nil {
			t.Fatalf("expected active approval for %s, got %+v", want, task)
		}
	}
	call(403, path+"/cancel", body("c-c", "cancel-1"), "", false)
	call(403, path+"/cancel", body("c-c", "cancel-1"), "https://example.org", true)
	call(400, path+"/cancel", `{"taskId":"c-c","commandId":"cancel-1","actor":"admin"}`, origin, false)
	call(400, path+"/cancel", `{"taskId":"c-c"}`, "", true)
	call(404, path+"/cancel", body("c-unknown", "cancel-1"), "", true)
	call(404, "runs/unknown/cancel", body("unknown", "cancel-1"), "", true)
	if v := parseView(call(200, path+"/cancel", body("c-c", "cancel-1"), origin, false)); v.Status != "pending" ||
		len(v.Tasks) != 4 || v.Tasks[3].State != "cancelled" || v.Tasks[3].Approval != nil ||
		v.Tasks[1].Approval == nil || v.Tasks[2].Approval == nil {
		t.Fatalf("cancel must leave sibling approvals active: %+v", v)
	}
	call(409, path+"/decision", decision(fork.Tasks[3].Approval), origin, false)
	call(409, path+"/cancel", body("c-c", "cancel-2"), "", true)
	if v := parseView(call(200, path+"/decision", decision(fork.Tasks[2].Approval), origin, false)); v.Status != "pending" ||
		len(v.Tasks) != 4 || v.Tasks[1].Approval == nil || v.Tasks[2].Approval != nil {
		t.Fatalf("decision changed the wrong approval: %+v", v)
	}
	if v := parseView(call(200, path+"/decision", decision(fork.Tasks[1].Approval), "", true)); v.Status != "completed" {
		t.Fatalf("parallel run did not finish: %+v", v)
	}
	call(409, path+"/cancel", body(fork.ID, "cancel-root"), "", true)
}
