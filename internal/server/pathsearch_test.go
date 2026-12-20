package server

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
)

const pathSearchCode = "test-local-path-operator"
const pathSearchBody = `{"kind":"folder","name":"private test gummy","scope":"home"}`

func TestLocalPathSearchOperator(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "")
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	name := filepath.Join(userHome, "private test gummy")
	if err := os.Mkdir(name, 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "private test gummy")
	if err := os.Mkdir(outside, 0700); err != nil {
		t.Fatal(err)
	}
	h, root := pathSearchHandler(t)
	w := pathSearchRequest(h, "/api/ui/find", pathSearchBody, origin, "", nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatal(w.Code, w.Body)
	}
	w = pathSearchRequest(h, "/api/login", `{"code":"`+pathSearchCode+`"}`, origin, "", nil)
	if w.Code != http.StatusNoContent {
		t.Fatal(w.Code, w.Body)
	}
	cookie := w.Result().Cookies()[0]
	for _, request := range []struct {
		origin, bearer string
		cookie         *http.Cookie
	}{
		{origin: origin, cookie: cookie},
		{origin: origin, bearer: "wrong", cookie: cookie},
		{origin: "http://example.org", bearer: pathSearchCode},
	} {
		w = pathSearchRequest(h, "/api/ui/find", pathSearchBody, request.origin, request.bearer, request.cookie)
		if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), name) {
			t.Fatal(w.Code, w.Body)
		}
	}
	w = pathSearchRequest(h, "/api/ui/find", pathSearchBody, "", pathSearchCode, nil)
	var result struct {
		Text string `json:"text"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil ||
		!strings.Contains(result.Text, "\nfolder  "+name+"\n") || strings.Contains(result.Text, outside) {
		t.Fatal(w.Code, w.Body)
	}

	log, err := root.ReadFile("audit.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{pathSearchCode, "private test gummy", userHome, `"scope"`, cookie.Value} {
		if strings.Contains(string(log), secret) {
			t.Fatal("local search leaked request or result data into audit")
		}
	}
	intents := make(map[string]bool)
	for line := range strings.SplitSeq(strings.TrimSpace(string(log)), "\n") {
		var event struct {
			Action        string `json:"action"`
			Status        int    `json:"status"`
			CorrelationID string `json:"correlationId"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event.Action != "local.find" {
			continue
		}
		if event.Status == 0 {
			intents[event.CorrelationID] = true
		}
		if event.Status == http.StatusOK {
			if event.CorrelationID == "" || !intents[event.CorrelationID] {
				t.Fatal("search result logged without its audit intent")
			}
			return
		}
	}
	t.Fatal("successful local search was not audited")
}

func TestLocalPathSearchProfiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tt := range []struct {
		profile string
		status  int
	}{
		{"connected", http.StatusOK},
		{"restricted", http.StatusForbidden},
		{"air-gapped", http.StatusForbidden},
	} {
		t.Run(tt.profile, func(t *testing.T) {
			t.Setenv("TUKTUK_PROFILE", tt.profile)
			h, _ := pathSearchHandler(t)
			w := pathSearchRequest(h, "/api/ui/find", pathSearchBody, origin, pathSearchCode, nil)
			if w.Code != tt.status {
				t.Fatal(w.Code, w.Body)
			}
		})
	}
}

func TestLocalPathSearchRejectsUnsafeRequests(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	t.Setenv("HOME", t.TempDir())
	h, _ := pathSearchHandler(t)
	for _, tt := range []struct {
		body   string
		status int
	}{
		{`{"kind":"folder","name":"../gummy","scope":"home"}`, http.StatusBadRequest},
		{`{"kind":"folder","name":"gummy","scope":"/tmp"}`, http.StatusBadRequest},
		{`{"kind":"folder","name":"gummy","scope":"home","root":"/"}`, http.StatusBadRequest},
		{`{"kind":"folder","name":"gummy\n","scope":"home"}`, http.StatusBadRequest},
		{`{"kind":"folder","name":" g ummy","scope":"home"}`, http.StatusBadRequest},
		{`{"kind":"folder","name":"` + strings.Repeat("é", 128) + `","scope":"home"}`, http.StatusBadRequest},
		{`{"kind":"unknown","name":"gummy","scope":"home"}`, http.StatusBadRequest},
		{`{"kind":"file","name":"` + strings.Repeat("x", 2048) + `","scope":"home"}`, http.StatusRequestEntityTooLarge},
	} {
		w := pathSearchRequest(h, "/api/ui/find", tt.body, origin, pathSearchCode, nil)
		if w.Code != tt.status {
			t.Fatal(w.Code, w.Body)
		}
	}
	t.Setenv("HOME", "not-an-absolute-path")
	w := pathSearchRequest(h, "/api/ui/find", pathSearchBody, origin, pathSearchCode, nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal(w.Code, w.Body)
	}
}

func TestBoundFindReviewIsPrivateAndSurvivesRestart(t *testing.T) {
	root := contractHome(t)
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	const name = "private local match"
	match := filepath.Join(userHome, name)
	if err := os.Mkdir(match, 0700); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/models":
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
		case "POST /v1/responses":
			body, err := io.ReadAll(r.Body)
			wire := string(body)
			turn := attempts.Add(1)
			if err != nil || strings.Contains(wire, userHome) || strings.Contains(wire, `"scope"`) {
				t.Error("unexpected disclosure to provider", err)
			}
			if strings.Contains(wire, `"function_call_output"`) {
				if turn == 1 || !strings.Contains(wire, `"call_id":"find-call"`) {
					t.Error("uncorrelated Find observation")
				}
				io.WriteString(w, `{"model":"demo","status":"completed","usage":{"output_tokens":8},"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Check the private Find results."}]}]}`)
			} else {
				fmt.Fprintf(w, `{"model":"demo","status":"completed","usage":{"output_tokens":8},"output":[{"type":"function_call","id":"fc_1","call_id":"find-call","name":"find_path","arguments":%q,"status":"completed"}]}`,
					`{"kind":"folder","name":"`+name+`"}`)
			}
		default:
			t.Error(r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer provider.Close()
	if err := home.Atomic(root, "models.json", []byte(fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":%q,"models":["demo"]}}}`, provider.URL+"/v1"))); err != nil {
		t.Fatal(err)
	}
	open := func() (http.Handler, func()) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		h, e, err := newHandler(ctx, root, host, pathSearchCode)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		stop := sync.OnceFunc(func() {
			cancel()
			e.Stop()
			e.Wait()
			if h.watchDone != nil {
				<-h.watchDone
			}
		})
		t.Cleanup(stop)
		return h, stop
	}
	h, stop := open()
	call := func(method, path string, cmd, dest any, status int) {
		t.Helper()
		data, err := json.Marshal(cmd)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, "/api/"+path, strings.NewReader(string(data)))
		r.Header.Set("Authorization", "Bearer "+pathSearchCode)
		w := contractResponse(t, h, r, status)
		if dest != nil {
			if err := json.Unmarshal(w.Body.Bytes(), dest); err != nil {
				t.Fatal(err)
			}
		}
	}
	var models []model.Account
	call(http.MethodGet, "models", nil, &models, http.StatusOK)
	if len(models) != 1 || !models[0].LocalFind {
		t.Fatal("local Find is not advertised in a connected profile")
	}
	pin := func(commandID string) engine.View {
		t.Helper()
		var preview engine.View
		call(http.MethodPost, "chat?summary=1", engine.ChatRequest{
			CommandID: commandID, Account: "lab", Model: "demo", Prompt: `["Look for a local match"]`,
			Tools: []string{"find_path"}, MaxTurns: 2,
		}, &preview, http.StatusOK)
		if len(preview.Tasks) != 1 || preview.Tasks[0].Model == nil {
			t.Fatal("missing model preview")
		}
		var pending engine.View
		call(http.MethodPost, "runs/"+preview.ID+"/model?summary=1", engine.ModelRequest{
			CommandID: "model-" + commandID, TaskID: preview.Tasks[0].ID, Seq: preview.Tasks[0].Model.Seq,
			Binding: models[0].Binding, MaxTurns: 2,
		}, &pending, http.StatusOK)
		if len(pending.Tasks) != 1 || pending.Tasks[0].Phase != "find" || pending.Tasks[0].Model == nil {
			t.Fatal("expected a bound Find review", pending)
		}
		return pending
	}
	pending := pin("chat-find")
	cmd := engine.FindDecision{
		RunID: pending.ID, TaskID: pending.Tasks[0].ID, Seq: pending.Tasks[0].Model.Seq,
		CommandID: "review-private-find", Scope: "home",
	}
	if attempts.Load() != 1 {
		t.Fatal("inference continued without a Find decision")
	}
	var queue engine.PageResult[engine.Activity]
	call(http.MethodGet, "activity?decisions=1", nil, &queue, http.StatusOK)
	if len(queue.Items) != 1 || queue.Items[0].ID != cmd.RunID || queue.Items[0].Phase != "find" || !queue.Items[0].Decision {
		t.Fatal("pending Find missing from decision activity", queue)
	}
	body, err := json.Marshal(cmd)
	if err != nil {
		t.Fatal(err)
	}
	const review = "ui/find?summary=1"
	login := pathSearchRequest(h, "/api/login", `{"code":"`+pathSearchCode+`"}`, origin, "", nil)
	if login.Code != http.StatusNoContent {
		t.Fatal(login.Code, login.Body)
	}
	for _, r := range []struct {
		origin, bearer string
		cookie         *http.Cookie
		status         int
	}{
		{origin, "", nil, http.StatusUnauthorized},
		{origin, "", login.Result().Cookies()[0], http.StatusForbidden},
		{"http://example.org", pathSearchCode, nil, http.StatusForbidden},
	} {
		w := pathSearchRequest(h, "/api/"+review, string(body), r.origin, r.bearer, r.cookie)
		if w.Code != r.status || strings.Contains(w.Body.String(), userHome) {
			t.Fatal(w.Code, w.Body)
		}
	}
	for _, extra := range []string{`"name":""`, `"kind":null`, `"root":"/"`, `"scope":"machine"`} {
		w := pathSearchRequest(h, "/api/"+review, strings.TrimSuffix(string(body), "}")+","+extra+"}", "", pathSearchCode, nil)
		if w.Code != http.StatusBadRequest {
			t.Fatal(w.Code, w.Body)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := httptest.NewRequest(http.MethodPost, "/api/"+review, strings.NewReader(string(body))).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+pathSearchCode)
	contractResponse(t, h, r, http.StatusRequestTimeout)

	// Absent a running HTTP request, restart must preserve the review without
	// contacting the provider or losing the binding to the pending task.
	stop()
	h, stop = open()
	var restored engine.View
	call(http.MethodGet, "runs/"+cmd.RunID, nil, &restored, http.StatusOK)
	if len(restored.Tasks) != 1 || restored.Tasks[0].Phase != "find" ||
		restored.Tasks[0].Model == nil || restored.Tasks[0].Model.Seq != cmd.Seq {
		t.Fatal("review did not survive restart", restored.Tasks)
	}
	t.Setenv("TUKTUK_PROFILE", "restricted")
	call(http.MethodPost, review, cmd, nil, http.StatusForbidden)
	t.Setenv("TUKTUK_PROFILE", "connected")
	if attempts.Load() != 1 {
		t.Fatal("an unauthorized or restarted request continued the model loop")
	}

	var result struct {
		Text string      `json:"text"`
		View engine.View `json:"view"`
	}
	call(http.MethodPost, review, cmd, &result, http.StatusOK)
	if result.View.Status != "completed" || len(result.View.Events) != 0 ||
		!strings.Contains(result.Text, "\nfolder  "+match+"\n") || attempts.Load() != 2 {
		t.Fatal("wrong result for approved Find", result)
	}
	var session engine.Session
	call(http.MethodGet, "sessions/"+cmd.RunID, nil, &session, http.StatusOK)
	if len(session.Messages) != 2 || session.Messages[1] != "Check the private Find results." ||
		len(session.ToolCalls) != 1 || session.ToolCalls[0].CallID != "find-call" ||
		session.ToolCalls[0].Result != agent.FindPrivate {
		t.Fatal("invalid session checkpoint", session)
	}
	auditLog := string(contractFile(t, root, "audit.jsonl"))
	for _, secret := range []string{pathSearchCode, name, userHome, cmd.CommandID, cmd.RunID, `"scope"`} {
		if strings.Contains(auditLog, secret) {
			t.Fatal("bound Find leaked request or result data into audit")
		}
	}
	if journal := string(contractFile(t, root, "runs/"+cmd.RunID+"/events.jsonl")); strings.Contains(journal, userHome) {
		t.Fatal("private search path entered the run journal")
	}

	stop()
	h, _ = open()
	// Replay must not consult the live filesystem or expose the original text.
	t.Setenv("HOME", "unavailable")
	call(http.MethodPost, review, cmd, &result, http.StatusOK)
	if result.View.Status != "completed" || result.Text != "" || attempts.Load() != 2 {
		t.Fatal("Find replay exposed private results or repeated inference", result)
	}
	conflict := cmd
	conflict.Scope = "reject"
	call(http.MethodPost, review, conflict, nil, http.StatusConflict)
	conflict.CommandID += "-new"
	call(http.MethodPost, review, conflict, nil, http.StatusConflict)

	pending = pin("chat-cancel")
	cmd.RunID, cmd.TaskID, cmd.Seq = pending.ID, pending.Tasks[0].ID, pending.Tasks[0].Model.Seq
	call(http.MethodPost, "runs/"+pending.ID+"/cancel", engine.CancelRequest{
		TaskID: cmd.TaskID, CommandID: "cancel-find",
	}, nil, http.StatusOK)
	call(http.MethodPost, review, cmd, nil, http.StatusConflict)
	if attempts.Load() != 3 {
		t.Fatal("a canceled review continued the model loop")
	}

	pending = pin("chat-reject")
	cmd.RunID, cmd.TaskID, cmd.Seq = pending.ID, pending.Tasks[0].ID, pending.Tasks[0].Model.Seq
	cmd.Scope = "reject"
	call(http.MethodPost, review, cmd, &result, http.StatusOK)
	if result.View.Status != "completed" || result.Text != "" || attempts.Load() != 5 ||
		len(result.View.Tasks[0].ToolCalls) != 1 || result.View.Tasks[0].ToolCalls[0].Result != agent.FindDeclined {
		t.Fatal("Find rejection did not continue without searching", result)
	}
}

func pathSearchHandler(t *testing.T) (http.Handler, *os.Root) {
	t.Helper()
	root, err := home.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	h, e, err := newHandler(ctx, root, host, pathSearchCode)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		e.Stop()
		e.Wait()
		if h.watchDone != nil {
			<-h.watchDone
		}
	})
	return h, root
}

func pathSearchRequest(h http.Handler, path, body, from, bearer string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, origin+path, strings.NewReader(body))
	if from != "" {
		r.Header.Set("Origin", from)
	}
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
