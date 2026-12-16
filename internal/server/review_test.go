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
	"tuktuk/internal/plan"
)

func TestActionReviewAPI(t *testing.T) {
	var writes atomic.Int32
	objects := make(chan string, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		writes.Add(1)
		select {
		case objects <- string(data):
		default:
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	root := effectHome(t, receiver.URL)
	setGrant := func(allowEdit bool) {
		t.Helper()
		config := fmt.Sprintf(`{"notify":{"url":%q,"strategy":"manual","gate":{"version":"v1","allowEdit":%t,"hooks":[{"type":"review"}]}}}`, receiver.URL+"/notify", allowEdit)
		if err := home.Atomic(root, "effects.json", []byte(config)); err != nil {
			t.Fatal(err)
		}
	}
	setGrant(true)
	secret := home.Token(32)
	handler, _, err := newHandler(t.Context(), root, host, secret)
	if err != nil {
		t.Fatal(err)
	}
	call := func(want int, method, path, body string, headers ...func(*http.Request)) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+"/api/"+path, strings.NewReader(body))
		for _, header := range headers {
			header(r)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}
	readView := func(w *httptest.ResponseRecorder) engine.View {
		t.Helper()
		var v engine.View
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }
	local := func(r *http.Request) { r.Header.Set("Origin", origin) }
	login := call(204, "POST", "login", fmt.Sprintf(`{"code":%q}`, secret), local)
	cookie := func(r *http.Request) { r.AddCookie(login.Result().Cookies()[0]) }
	request := func(v engine.View, decision, command, body string) string {
		r := v.Task.Review
		out := fmt.Sprintf(`{"taskId":%q,"stepId":%q,"approvalSeq":%d,"digest":%q,"policyDigest":%q,"decision":%q,"commandId":%q`, v.Task.ID, r.StepID, r.ApprovalSeq, r.Digest, r.PolicyDigest, decision, command)
		if body != "" {
			out += `,"body":` + body
		}
		return out + "}"
	}

	started := call(200, "POST", "runs", `{"planId":"notify","commandId":"start","input":{}}`, bearer)
	initial := readView(started)
	if initial.Status != "pending" || initial.Task.Review == nil || initial.Task.Approval != nil {
		t.Fatalf("expected action review, not ordinary approval: %+v", initial.Task)
	}
	path := "runs/" + initial.ID
	endpoint := path + "/review"
	approve := request(initial, "approve", "approve-first", "")
	call(401, "POST", endpoint, approve, local)
	call(403, "POST", endpoint, approve, cookie)
	call(403, "POST", endpoint, approve, cookie, func(r *http.Request) { r.Header.Set("Origin", "http://example.org") })
	call(403, "POST", endpoint, approve, bearer, func(r *http.Request) { r.Header.Set("Origin", "http://example.org") })
	call(403, "POST", endpoint, approve, bearer, func(r *http.Request) { r.Host = "example.org" })
	call(409, "POST", path+"/decision", fmt.Sprintf(`{"runId":%q,"stepId":%q,"approvalSeq":%d,"decision":"approve","commandId":"ordinary"}`, initial.ID, initial.Task.Review.StepID, initial.Task.Review.ApprovalSeq), bearer)

	const head, tail = `{"amount":[9007199254740993123456789,"`, `"]}`
	padding := strings.Repeat("a", plan.MaxInput-len(head)-len(tail))
	for _, raw := range []string{
		`null`,
		approve + ` {}`,
		strings.TrimSuffix(approve, "}") + `,"actor":"local-operator"}`,
		strings.TrimSuffix(approve, "}") + `,"commandId":"different"}`,
		strings.Replace(approve, `"approvalSeq":`, `"ApprovalSeq":`, 1),
		request(initial, "approve", "extra-object", `{}`),
		request(initial, "reject", "extra-null", `null`),
		request(initial, "retry", "unknown", ""),
		request(initial, "edit", "no-body", ""),
		request(initial, "edit", "array", `[]`),
		request(initial, "edit", "duplicate", `{"amount":1,"amount":2}`),
		request(initial, "edit", "too-large", head+padding+"a"+tail),
	} {
		call(400, "POST", endpoint, raw, bearer)
	}
	call(413, "POST", endpoint, approve+strings.Repeat(" ", plan.MaxInput+2049-len(approve)), bearer)
	call(409, "POST", endpoint, strings.Replace(approve, initial.Task.Review.Digest, strings.Repeat("0", 64), 1), bearer)
	call(409, "POST", endpoint, strings.Replace(approve, initial.Task.Review.PolicyDigest, strings.Repeat("0", 64), 1), bearer)
	if got := call(200, "GET", path, "", cookie).Body.String(); got != started.Body.String() || writes.Load() != 0 {
		t.Fatal("a rejected request changed or dispatched the review")
	}

	proposal := head + padding + tail
	edited := readView(call(200, "POST", endpoint, request(initial, "edit", "edit", proposal), cookie, local))
	if r := edited.Task.Review; edited.Status != "pending" || r == nil || r.ApprovalSeq <= initial.Task.Review.ApprovalSeq || r.Body != proposal || writes.Load() != 0 {
		t.Fatalf("edit should park exact new evidence without dispatching: status=%s, review=%t, writes=%d", edited.Status, r != nil, writes.Load())
	}
	call(409, "POST", endpoint, approve, bearer)
	approval := request(edited, "approve", "approve-edited", "")
	completed := readView(call(200, "POST", endpoint, approval, bearer))
	if completed.Status != "completed" || completed.Task.Review != nil {
		t.Fatalf("approval did not complete: %+v", completed.Task)
	}
	select {
	case got := <-objects:
		if got != edited.Task.Review.Body {
			t.Fatalf("receiver body of %d bytes differs from reviewed body of %d bytes", len(got), len(edited.Task.Review.Body))
		}
	default:
		t.Fatal("receiver got no approved body")
	}
	call(409, "POST", endpoint, approval, bearer)

	setGrant(false)
	locked := readView(call(200, "POST", "runs", `{"planId":"notify","commandId":"locked","input":{}}`, bearer))
	if locked.Task.Review == nil || locked.Task.Review.AllowEdit {
		t.Fatalf("expected a noneditable review: %+v", locked.Task)
	}
	endpoint = "runs/" + locked.ID + "/review"
	call(403, "POST", endpoint, request(locked, "edit", "forbidden-edit", `{}`), cookie, local)
	rejected := readView(call(200, "POST", endpoint, request(locked, "reject", "reject", ""), cookie, local))
	if rejected.Status != "rejected" || rejected.Task.Review != nil || writes.Load() != 1 {
		t.Fatalf("rejected review changed external delivery: %+v, writes=%d", rejected.Task, writes.Load())
	}
}
