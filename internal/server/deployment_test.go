package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"tuktuk/internal/audit"
	"tuktuk/internal/deployment"
)

func TestDeploymentRestart(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const host = "127.0.0.1:9123"
	for _, profile := range []string{"connected", "restricted", "air-gapped"} {
		t.Setenv("TUKTUK_PROFILE", profile)
		ctx, cancel := context.WithCancel(t.Context())
		h, _, err := newHandler(ctx, root, host, "operator")
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		probe := func(method, path string, want int) {
			t.Helper()
			r := httptest.NewRequest(method, path, nil)
			r.Host = host
			r.Header.Set("Authorization", "Bearer operator")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s %s: got %d, want %d", profile, path, w.Code, want)
			}
		}
		probe("GET", "/api/ui/layout", 200)
		if profile != "connected" {
			probe("POST", "/hooks/source", 403)
			probe("POST", "/api/ui/deliver/source", 403)
			probe("GET", "/api/ui/events", 204)
			probe("POST", "/api/plugins/import", 403)
			probe("POST", "/api/plugins/privatewidget/enable", 403)
			probe("GET", "/api/plugins/privatewidget/export", 403)
			probe("GET", "/api/plugins/cards", 403)
			probe("GET", "/api/plugins/builtins", 403)
			probe("POST", "/api/plugins/builtins/distribution", 403)
			probe("POST", "/api/plugins/builtins/mcp/permission", 403)
			probe("POST", "/api/plugins/builtins/mcp/run", 403)
			probe("POST", "/api/plugins/preview", 403)
			for _, action := range []string{"disable", "remove", "update"} {
				probe("POST", "/api/plugins/privatewidget/"+action, 403)
			}
		}
		cancel()
	}
	data, err := root.ReadFile("audit.jsonl")
	if err != nil || !bytes.Contains(data, []byte("plugin.denied")) || bytes.Contains(data, []byte("privatewidget")) || bytes.Contains(data, []byte("operator")) {
		t.Fatal("expected a denial without resource or credential data", err)
	}
	t.Setenv("TUKTUK_PROFILE", "invalid")
	if _, _, err := newHandler(t.Context(), root, host, "operator"); err == nil {
		t.Fatal("unknown profile accepted")
	}
	t.Setenv("TUKTUK_PROFILE", "restricted")
	if err := root.Remove("audit.jsonl"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := newHandler(t.Context(), root, host, "operator"); err == nil {
		t.Fatal("accepted missing audit history")
	}
}

func TestAuditFailureStopsActions(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	log, err := audit.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	a := api{log: log, profile: deployment.Restricted}
	calls := 0
	handler := a.audited("run.start", func(w http.ResponseWriter, r *http.Request) {
		calls++
		if err := root.Remove("audit-head.json"); err != nil {
			t.Fatal(err)
		}
		w.Write([]byte("result"))
	})
	for range 2 {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest("POST", "/api/runs", nil))
		if w.Code != http.StatusServiceUnavailable || bytes.Contains(w.Body.Bytes(), []byte("result")) {
			t.Fatal(w.Code, w.Body)
		}
	}
	if calls != 1 {
		t.Fatal("action executed without a durable audit intent")
	}
}
