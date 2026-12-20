package server

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuktuk/internal/home"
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
