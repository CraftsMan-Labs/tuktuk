package server

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"tuktuk/internal/connector"
	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/store"
)

func contractHome(t *testing.T) *os.Root {
	t.Helper()
	t.Setenv("TUKTUK_PROFILE", "connected")
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	if err := home.Dir(root, "workflows"); err != nil {
		t.Fatal(err)
	}
	if err := home.Atomic(root, "workflows/review.json", []byte(workflow)); err != nil {
		t.Fatal(err)
	}
	return root
}

func contractHandler(t *testing.T, root *os.Root, secret string) (http.Handler, *engine.Engine) {
	t.Helper()
	h, e, err := newHandler(t.Context(), root, host, secret)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		e.Stop()
		e.Wait()
		<-h.watchDone
	})
	return h, e
}

func contractFile(t *testing.T, root *os.Root, name string) []byte {
	t.Helper()
	b, err := root.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func contractResponse(t *testing.T, h http.Handler, r *http.Request, status int) *httptest.ResponseRecorder {
	t.Helper()
	r.Host = host
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status || w.Header().Get("Location") != "" {
		t.Fatalf("%s %s: got %d, want %d; location %q, body %q", r.Method, r.RequestURI, w.Code, status, w.Header().Get("Location"), w.Body)
	}
	return w
}

func TestAPIV1Parity(t *testing.T) {
	root := contractHome(t)
	const legacyID = "00000000000000000000000000000000"
	const journal = "runs/" + legacyID + "/events.jsonl"
	fixture, err := os.ReadFile("../engine/testdata/approve.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if err := home.Dir(root, "runs/"+legacyID); err != nil {
		t.Fatal(err)
	}
	if err := home.Atomic(root, journal, fixture); err != nil {
		t.Fatal(err)
	}
	secret := home.Token(32)
	h, _ := contractHandler(t, root, secret)
	discovery := httptest.NewRequest(http.MethodGet, "/api", nil)
	w := contractResponse(t, h, discovery, http.StatusOK)
	if w.Body.String() != `{"versions":[{"version":"v1","basePath":"/api/v1"}]}` || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unexpected discovery response", w.Body)
	}
	discovery.Header.Set("Origin", "http://another.local")
	contractResponse(t, h, discovery, http.StatusForbidden)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, target, body, from string, bearer bool, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+target, strings.NewReader(body))
		// Use the same origin-form target a browser sends to the local listener.
		r.RequestURI = r.URL.RequestURI()
		if from != "" {
			r.Header.Set("Origin", from)
		}
		if bearer {
			r.Header.Set("Authorization", "Bearer "+secret)
		} else {
			for _, cookie := range jar.Cookies(r.URL) {
				r.AddCookie(cookie)
			}
		}
		w := contractResponse(t, h, r, status)
		jar.SetCookies(r.URL, w.Result().Cookies())
		return w
	}
	login := `{"code":"` + secret + `"}`
	call("GET", "/api/v1/runs", "", "", false, 401)
	call("GET", "/api/v1/runs/"+legacyID+"/events", "", "", false, 401)
	call("POST", "/api/v1/login", login, "", true, 403)
	call("POST", "/api/v1/login", `{"code":"wrong"}`, origin, false, 401)
	w = call("POST", "/api/v1/login", login, origin, false, 204)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Path != "/api/" || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Value == secret {
		t.Fatal("v1 login changed the session boundary")
	}
	// Check the jar sends the v1 cookie to the unversioned endpoint, then
	// replace it by logging in through the unversioned endpoint.
	if got := call("GET", "/api/plans", "", "", false, 200).Body.String(); got != `["review"]` {
		t.Fatal(got)
	}
	call("POST", "/api/login", login, origin, false, 204)
	if got := call("GET", "/api/v1/plans", "", "", false, 200).Body.String(); got != `["review"]` {
		t.Fatal(got)
	}

	start := `{"planId":"review","commandId":"v1-start","input":{}}`
	call("POST", "/api/v1/runs", start, "", false, 403)
	call("POST", "/api/v1/runs", start, "http://another.local", true, 403)
	badHost := httptest.NewRequest("POST", "/api/v1/runs", strings.NewReader(start))
	badHost.Header.Set("Authorization", "Bearer "+secret)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, badHost)
	if w.Code != http.StatusForbidden {
		t.Fatal("bearer bypassed the trusted Host check", w.Code)
	}
	badOrigin := httptest.NewRequest("POST", "/api/v1/runs", strings.NewReader(start))
	badOrigin.Header.Set("Authorization", "Bearer "+secret)
	badOrigin.Header.Add("Origin", origin)
	badOrigin.Header.Add("Origin", origin)
	contractResponse(t, h, badOrigin, 403)
	audit := contractFile(t, root, "audit.jsonl")
	created := call("POST", "/api/v1/runs", start, origin, false, 200).Body.Bytes()
	var run engine.View
	if err := json.Unmarshal(created, &run); err != nil || run.ID == "" || run.Status != "pending" || run.Approval == nil {
		t.Fatal("expected a pending run", string(created), err)
	}
	if got := call("POST", "/api/runs", start, "", true, 200).Body.Bytes(); !bytes.Equal(created, got) {
		t.Fatal("switching API paths changed command identity", string(got))
	}
	call("POST", "/api/v1/runs", strings.Replace(start, "{}", `{"changed":true}`, 1), "", true, 409)
	base := "/runs/" + run.ID
	for _, tc := range []struct {
		method string
		suffix string
		body   string
		status int
	}{
		{"GET", "/models", "", 200},
		{"POST", "/models/login", "{}", 400},
		{"POST", "/models/logout", "{}", 400},
		{"GET", "/runs", "", 200},
		{"GET", base, "", 200},
		{"GET", base + "?after=1&limit=1", "", 200},
		{"GET", base + "?after=1&after=2", "", 400},
		{"POST", base + "/review", "{}", 400},
		{"POST", base + "/model", "{}", 400},
		{"POST", base + "/workspace", "{}", 400},
		{"POST", base + "/agent-review", "{}", 400},
		{"POST", base + "/resolve", "{}", 400},
		{"POST", base + "/cancel", "{}", 400},
		{"POST", base + "/signals", "{}", 400},
	} {
		legacy := call(tc.method, "/api"+tc.suffix, tc.body, "", true, tc.status)
		versioned := call(tc.method, "/api/v1"+tc.suffix, tc.body, "", true, tc.status)
		if versioned.Body.String() != legacy.Body.String() || versioned.Header().Get("Content-Type") != legacy.Header().Get("Content-Type") {
			t.Fatalf("response changed for %s %s", tc.method, tc.suffix)
		}
	}
	call("GET", "/api/v1/models", "", "", false, 403)
	call("POST", "/api/v1"+base+"/signals", "{}", origin, false, 403)
	decision := fmt.Sprintf(`{"runId":%q,"stepId":%q,"approvalSeq":%d,"decision":"approve","commandId":"v1-approval"}`, run.ID, run.Approval.StepID, run.Approval.ApprovalSeq)
	call("POST", "/api/v1"+base+"/decision", decision, "", true, 200)
	call("POST", "/api"+base+"/decision", decision, "", true, 409)

	for _, tc := range []struct{ id, cursor, first string }{
		{run.ID, "2", "id: 3\n"},
		{legacyID, "3", "id: 4\n"},
	} {
		var stream string
		for _, prefix := range []string{"/api", "/api/v1"} {
			r := httptest.NewRequest("GET", prefix+"/runs/"+tc.id+"/events?after=1", nil)
			r.Header.Set("Authorization", "Bearer "+secret)
			r.Header.Set("Last-Event-ID", tc.cursor)
			w := contractResponse(t, h, r, 200)
			if !w.Flushed || w.Header().Get("Content-Type") != "text/event-stream" || !strings.HasPrefix(w.Body.String(), tc.first) {
				t.Fatal("SSE did not flush or honor the resume cursor", w.Body)
			}
			if stream != "" && stream != w.Body.String() {
				t.Fatal("versioned stream changed the committed suffix", w.Body)
			}
			stream = w.Body.String()
		}
	}
	for _, prefix := range []string{"/api", "/api/v1"} {
		path := prefix + "/runs/" + legacyID + "/events?notify=1&after="
		w := call("GET", path+"3", "", "", false, 200)
		if !w.Flushed || w.Body.String() != "data: {}\n\n" {
			t.Fatal("notification stream exposed an event payload or cursor", w.Body)
		}
		call("GET", path+"5", "", "", false, 204)
	}
	if got := contractFile(t, root, journal); !bytes.Equal(fixture, got) {
		t.Fatal("historical journal was rewritten")
	}
	data := contractFile(t, root, "audit.jsonl")[len(audit):]
	if bytes.Contains(data, []byte(secret)) || bytes.Contains(data, []byte(run.ID)) || bytes.Contains(data, []byte("v1-approval")) {
		t.Fatal("audit disclosed request data")
	}
	type record struct {
		Action string `json:"action"`
		Status int    `json:"status"`
		ID     string `json:"correlationId"`
	}
	var entries []record
	for line := range bytes.Lines(data) {
		var entry record
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
	}
	if len(entries) < 6 || len(entries)%2 != 0 {
		t.Fatal("expected pairs of audit intents and results", entries)
	}
	for i := range len(entries) / 2 {
		x, y := entries[2*i], entries[2*i+1]
		if x.Status != 0 || y.Status == 0 || x.ID == "" || x.ID != y.ID || x.Action != y.Action {
			t.Fatal("action missing a correlated audit intent or result", x, y)
		}
	}
	for _, i := range []int{1, 3} {
		if got := entries[i]; got.Action != "run.start" || got.Status != 200 {
			t.Fatal("both API paths must audit a successful start", got)
		}
	}
	if x, y := entries[len(entries)-3], entries[len(entries)-1]; x.Action != "run.decision" || x.Status != 200 || y.Action != "run.decision" || y.Status != 409 {
		t.Fatal("both API paths must audit approval outcomes", x, y)
	}
}

func TestAPIV1RejectsAmbiguousTargets(t *testing.T) {
	root := contractHome(t)
	if err := home.Atomic(root, "connectors.json", []byte(hookTestConfig)); err != nil {
		t.Fatal(err)
	}
	secret := home.Token(32)
	h, e := contractHandler(t, root, secret)
	audit := contractFile(t, root, "audit.jsonl")
	const start = `{"planId":"review","commandId":"must-not-start","input":{}}`
	for _, tc := range []struct {
		target string
		status int
	}{
		{"/api/v2/runs", 404}, {"/api/V1/runs", 404}, {"/api/v01/runs", 404}, {"/api/v1.0/runs", 404},
		{"/api/v1/api/runs", 404}, {"/api/v1/v2/runs", 404}, {"/api/v1/plugins/import", 404},
		{"/api/v1/runs/", 400}, {"/api/v1//runs", 400}, {"/api//v1/runs", 400}, {"//api/v1/runs", 400},
		{"/api/v1/../runs", 400}, {"/other/../api/v1/runs", 400}, {"/api/v1/./runs", 400},
		{"/%61pi/v1/runs", 400}, {"/api/%761/runs", 400}, {"/api%2fv1/runs", 400},
		{"/api/v1%2Fruns", 400}, {"/api/v1/runs%252f", 400}, {"/api/v1/runs%5c", 400},
		{origin + "/api/v1/runs", 400},
	} {
		r := httptest.NewRequest("POST", tc.target, strings.NewReader(start))
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("Origin", origin)
		contractResponse(t, h, r, tc.status)
	}
	login := `{"code":"` + secret + `"}`
	for _, tc := range []struct {
		target string
		status int
	}{{"/api/v2/login", 404}, {"/api/v1/%6cogin", 400}, {"/api/login/../v1/login", 400}} {
		r := httptest.NewRequest("POST", tc.target, strings.NewReader(login))
		r.Header.Set("Origin", origin)
		if w := contractResponse(t, h, r, tc.status); len(w.Result().Cookies()) != 0 {
			t.Fatal("noncanonical request minted a session", tc.target)
		}
	}
	registry, err := connector.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	grant := registry["crm"]
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	signed := func(path string) *http.Request {
		r := httptest.NewRequest("POST", path, strings.NewReader(hookTestBody))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-TukTuk-Timestamp", ts)
		r.Header.Set("X-TukTuk-Signature", grant.Sign(ts, []byte(hookTestBody)))
		return r
	}
	contractResponse(t, h, signed("/api/v1/hooks/crm"), 401)
	r := signed("/api/v1/hooks/crm")
	r.Header.Set("Authorization", "Bearer "+secret)
	contractResponse(t, h, r, 404)
	contractResponse(t, h, signed("/api/v1/../../hooks/crm"), 400)
	contractResponse(t, h, signed("/hooks/../api/v1/runs"), 400)
	if len(e.List()) != 0 || !bytes.Equal(audit, contractFile(t, root, "audit.jsonl")) {
		t.Fatal("a rejected request entered an action handler")
	}
	contractResponse(t, h, signed("/hooks/crm"), 200)
	if len(e.List()) != 1 {
		t.Fatal("canonical signed route did not deliver")
	}
	if err := root.Remove("audit-head.json"); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"/api", "/api/v1"} {
		r := httptest.NewRequest("POST", prefix+"/runs", strings.NewReader(start))
		r.Header.Set("Authorization", "Bearer "+secret)
		contractResponse(t, h, r, 503)
	}
	if len(e.List()) != 1 {
		t.Fatal("run started without a durable audit intent")
	}
}

func TestAPIResourceCapacityStatus(t *testing.T) {
	w := httptest.NewRecorder()
	reply(w, nil, fmt.Errorf("private operational detail: %w", store.ErrCapacity))
	if w.Code != 507 || w.Body.String() != "Insufficient Storage\n" {
		t.Fatal(w.Code, w.Body.String())
	}
}
