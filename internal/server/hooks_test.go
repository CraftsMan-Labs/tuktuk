package server

import (
	"bufio"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"tuktuk/internal/connector"
	"tuktuk/internal/home"
)

const hookTestKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
const hookTestConfig = `{"crm":{"secret":"` + hookTestKey + `","adapter":"generic","event":"updated","planId":"review"}}`
const hookTestBody = ` {"version":1,"event":"updated","deliveryId":"receipt","payload":{"text":"private-event-data"}} `

func TestHookTransportBoundary(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := home.Atomic(root, "connectors.json", []byte(hookTestConfig)); err != nil {
		t.Fatal(err)
	}
	secret := home.Token(32)
	h, e, err := newHandler(t.Context(), root, host, secret)
	if err != nil {
		t.Fatal(err)
	}
	if err := home.Atomic(root, "workflows/review.json", []byte(workflow)); err != nil {
		t.Fatal(err)
	}
	registry, err := connector.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	grant := registry["crm"]
	const path = "/hooks/crm"
	const contentType = "application/json"
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	signed := func(method, target, body string) *http.Request {
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		r.Host = host
		r.Header.Set("Content-Type", contentType)
		r.Header.Set("X-TukTuk-Timestamp", timestamp)
		r.Header.Set("X-TukTuk-Signature", grant.Sign(timestamp, []byte(body)))
		return r
	}
	check := func(t *testing.T, r *http.Request, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", r.Method, r.RequestURI, w.Code, status, w.Body.String())
		}
		if w.Header().Get("Location") != "" || strings.Contains(w.Body.String(), "private-event-data") ||
			strings.Contains(w.Body.String(), hookTestKey) || strings.Contains(w.Body.String(), secret) {
			t.Fatal("hook response redirected or disclosed private data")
		}
		return w
	}

	t.Run("canonical target", func(t *testing.T) {
		for _, target := range []string{
			"/hooks", "/hooks/", "/hooks/crm/", "/hooks/crm?", "/hooks/crm?q=1",
			"/hooks/%63rm", "/ho%6fks/crm", "/hooks%2fcrm", "/hooks//crm", "//hooks/crm",
			"/./hooks/crm", "/other/../hooks/crm", "/hooks/../api/runs", origin + path,
		} {
			check(t, signed(http.MethodPost, target, hookTestBody), http.StatusBadRequest)
		}
		w := check(t, signed(http.MethodGet, path, hookTestBody), http.StatusMethodNotAllowed)
		if w.Header().Get("Allow") != http.MethodPost {
			t.Fatal("hook did not advertise POST as its only method")
		}
		r := signed(http.MethodPost, path, hookTestBody)
		r.Host = "localhost:12345"
		check(t, r, http.StatusForbidden)
	})

	t.Run("credentials and content", func(t *testing.T) {
		login := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"code":"`+secret+`"}`))
		login.Host = host
		login.Header.Set("Origin", origin)
		cookie := check(t, login, http.StatusNoContent).Result().Cookies()[0]
		for _, tc := range []struct {
			name, value string
			status      int
		}{
			{"Origin", origin, http.StatusForbidden},
			{"Origin", "", http.StatusForbidden},
			{"Cookie", cookie.Name + "=" + cookie.Value, http.StatusForbidden},
			{"Authorization", "Bearer " + secret, http.StatusForbidden},
			{"Content-Encoding", "gzip", http.StatusBadRequest},
			{"Content-Type", contentType, http.StatusBadRequest},
			{"X-TukTuk-Timestamp", timestamp, http.StatusUnauthorized},
			{"X-TukTuk-Signature", grant.Sign(timestamp, []byte(hookTestBody)), http.StatusUnauthorized},
		} {
			r := signed(http.MethodPost, path, hookTestBody)
			r.Header.Add(tc.name, tc.value)
			check(t, r, tc.status)
		}
		// A chunked request cannot hide operator credentials in a trailer.
		raw := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: %s\r\nX-TukTuk-Timestamp: %s\r\nX-TukTuk-Signature: %s\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\nCookie: %s=%s\r\n\r\n",
			path, host, contentType, timestamp, grant.Sign(timestamp, []byte(hookTestBody)), len(hookTestBody), hookTestBody, cookie.Name, cookie.Value)
		r, err := http.ReadRequest(bufio.NewReader(strings.NewReader(raw)))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		check(t, r, http.StatusBadRequest)
		check(t, signed(http.MethodGet, "/api/runs", hookTestBody), http.StatusUnauthorized)
		check(t, signed(http.MethodPost, "/api/runs", hookTestBody), http.StatusUnauthorized)
	})

	t.Run("exact body and size", func(t *testing.T) {
		check(t, signed(http.MethodPost, "/hooks/unknown", hookTestBody), http.StatusUnauthorized)
		r := signed(http.MethodPost, path, strings.TrimSpace(hookTestBody))
		r.Header.Set("X-TukTuk-Signature", grant.Sign(timestamp, []byte(hookTestBody)))
		check(t, r, http.StatusUnauthorized)
		malformed := `{"payload":"private-event-data"`
		r = signed(http.MethodPost, path, malformed)
		r.Header.Set("X-TukTuk-Signature", grant.Sign(timestamp, []byte(hookTestBody)))
		check(t, r, http.StatusUnauthorized)
		check(t, signed(http.MethodPost, path, malformed), http.StatusBadRequest)
		ungranted := strings.Replace(hookTestBody, `"event":"updated"`, `"event":"unknown"`, 1)
		check(t, signed(http.MethodPost, path, ungranted), http.StatusForbidden)
		r = signed(http.MethodPost, path, hookTestBody)
		stale := strconv.FormatInt(time.Now().Add(-301*time.Second).Unix(), 10)
		r.Header.Set("X-TukTuk-Timestamp", stale)
		r.Header.Set("X-TukTuk-Signature", grant.Sign(stale, []byte(hookTestBody)))
		check(t, r, http.StatusUnauthorized)
		limit := hookTestBody + strings.Repeat(" ", connector.MaxEnvelopeBytes-len(hookTestBody))
		r = signed(http.MethodPost, path, limit+" ")
		r.ContentLength = -1
		check(t, r, http.StatusRequestEntityTooLarge)
		withPayloadSize := func(size int) string {
			const payloadPrefix, payloadSuffix = `{"text":"`, `"}`
			return `{"version":1,"event":"updated","deliveryId":"payload-limit","payload":` +
				payloadPrefix + strings.Repeat("x", size-len(payloadPrefix)-len(payloadSuffix)) + payloadSuffix + `}`
		}
		check(t, signed(http.MethodPost, path, withPayloadSize(connector.MaxPayloadBytes+1)), http.StatusRequestEntityTooLarge)
		if runs := e.List(); len(runs) != 0 {
			t.Fatalf("rejected hook requests created %d runs", len(runs))
		}
		w := check(t, signed(http.MethodPost, path, limit), http.StatusOK)
		var ack map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &ack); err != nil || len(ack) != 2 || ack["runId"] == "" || ack["result"] != "started" {
			t.Fatalf("invalid hook acknowledgement: %s", w.Body.String())
		}
		check(t, signed(http.MethodPost, path, withPayloadSize(connector.MaxPayloadBytes)), http.StatusOK)
	})

	t.Run("workspace needs session, origin and source signature", func(t *testing.T) {
		const target = "/api/ui/deliver/crm"
		body := strings.Replace(hookTestBody, "receipt", "workspace", 1)
		login := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"code":"`+secret+`"}`))
		login.Host = host
		login.Header.Set("Origin", origin)
		cookie := check(t, login, http.StatusNoContent).Result().Cookies()[0]
		request := func() *http.Request {
			r := signed("POST", target, body)
			r.Header.Set("Origin", origin)
			r.AddCookie(cookie)
			return r
		}
		r := request()
		r.Header.Del("Cookie")
		check(t, r, http.StatusUnauthorized)
		r = request()
		r.Header.Del("Origin")
		check(t, r, http.StatusForbidden)
		r = request()
		r.Header.Del(hookSignature)
		check(t, r, http.StatusUnauthorized)
		r = request()
		r.Header.Set(hookSignature, grant.Sign(timestamp, []byte("different")))
		check(t, r, http.StatusUnauthorized)
		start := check(t, request(), http.StatusOK)
		var first, retry map[string]string
		if json.Unmarshal(start.Body.Bytes(), &first) != nil || first["result"] != "started" || first["runId"] == "" {
			t.Fatal("workspace did not start a run")
		}
		w := check(t, signed("POST", path, body), http.StatusOK)
		if json.Unmarshal(w.Body.Bytes(), &retry) != nil || retry["result"] != "duplicate" || retry["runId"] != first["runId"] {
			t.Fatal("workspace delivery did not deduplicate against signed hook")
		}
	})

	t.Run("invalid registry fails closed on reload", func(t *testing.T) {
		before := len(e.List())
		if err := home.Atomic(root, "connectors.json", []byte(hookTestConfig+" broken")); err != nil {
			t.Fatal(err)
		}
		body := strings.Replace(hookTestBody, `"receipt"`, `"second"`, 1)
		check(t, signed(http.MethodPost, path, body), http.StatusInternalServerError)
		if after := len(e.List()); after != before {
			t.Fatalf("registry failure changed runs: got %d, want %d", after, before)
		}
	})
}

func TestHookRegistryValidationAtStartup(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := home.Atomic(root, "connectors.json", []byte(hookTestConfig+" broken")); err != nil {
		t.Fatal(err)
	}
	_, _, err = newHandler(t.Context(), root, host, home.Token(32))
	if err == nil || !strings.Contains(err.Error(), "connectors.json") || strings.Contains(err.Error(), hookTestKey) {
		t.Fatal("startup did not safely reject an invalid connectors.json")
	}
}
