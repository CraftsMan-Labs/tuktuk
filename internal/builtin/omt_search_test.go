package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func connectedTestRoot(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func connectedTestConfig(t *testing.T, root *os.Root, name string, config any) {
	t.Helper()
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func connectedTestAction(t *testing.T, page Page, op string) Action {
	t.Helper()
	for _, action := range page.Actions {
		if action.Op == op {
			return action
		}
	}
	t.Fatalf("action %q not available in %q", op, page.Text)
	return Action{}
}

func TestOMTWebSearchDoesNotFollowResultsOrRedirects(t *testing.T) {
	const token = "private-search-test-token"
	const query = "left & format=html"
	var targetReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			if r.Header.Get("Authorization") != "Bearer "+token || r.URL.Query().Get("q") != query || r.URL.Query().Get("format") != "json" {
				t.Error("search did not preserve the approved credential and encoded query")
			}
			w.Header().Set("Content-Type", "application/json")
			base := "http://" + r.Host
			fmt.Fprintf(w, `{"results":[{"title":%q,"url":%q,"content":"known result"},{"title":"unapproved","url":%q}]}`, "result "+token, base+"/source", base+"/not-approved")
		case "/source", "/not-approved":
			targetReads.Add(1)
			if r.Header.Get("Authorization") != "" {
				t.Error("provider credential reached a document endpoint")
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			fmt.Fprint(w, "Retrieved passage\x1b[31m")
		case "/redirect":
			http.Redirect(w, r, "/source", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	root := connectedTestRoot(t)
	cfg := webSearchConfig{
		Providers: map[string]webSearchProvider{"fixture": {URL: server.URL + "/search", Token: token}},
		Sources: map[string]string{"document": server.URL + "/source"},
	}
	connectedTestConfig(t, root, "omt-search.json", cfg)
	call := func(req Request) (Page, error) {
		return openWebSearch(t.Context(), Host{Root: root}, req)
	}
	home, err := call(Request{Op: "open"})
	if err != nil {
		t.Fatal(err)
	}
	search := connectedTestAction(t, home, "search")
	results, err := call(Request{Op: search.Op, Key: search.Key, Input: query})
	if err != nil || targetReads.Load() != 0 || strings.Contains(results.Text, token) || !strings.Contains(results.Text, "known result") {
		t.Fatalf("search leaked its credential, fetched a result, or lost its results: %q, %v", results.Text, err)
	}
	retrieve := connectedTestAction(t, results, "retrieve")
	if retrieve.Label != "Retrieve document" {
		t.Fatalf("search offered an unapproved source: %s", retrieve.Label)
	}
	if _, err := call(Request{Op: "retrieve", Key: "unapproved:" + server.URL + "/not-approved"}); err == nil {
		t.Fatal("arbitrary retrieval was accepted")
	}
	page, err := call(Request{Op: retrieve.Op, Key: retrieve.Key})
	if err != nil || targetReads.Load() != 1 || strings.ContainsRune(page.Context, '\x1b') || !strings.Contains(page.Context, `Retrieved passage\u001b[31m`) {
		t.Fatalf("approved retrieval returned unsafe or missing text: %q, %v", page.Context, err)
	}
	cfg.Sources["document"] = server.URL + "/redirect"
	connectedTestConfig(t, root, "omt-search.json", cfg)
	if _, err := call(Request{Op: retrieve.Op, Key: retrieve.Key}); err == nil {
		t.Fatal("stale approval retargeted retrieval")
	}
	home, err = call(Request{Op: "open"})
	if err != nil {
		t.Fatal(err)
	}
	retrieve = connectedTestAction(t, home, "retrieve")
	if _, err := call(Request{Op: retrieve.Op, Key: retrieve.Key}); err == nil || targetReads.Load() != 1 {
		t.Fatalf("retrieval followed an unapproved redirect: %v", err)
	}
}

func TestOMTWebRetrievalBoundsPreviewAndRejectsBinary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/binary" {
			w.Header().Set("Content-Type", "application/octet-stream")
			fmt.Fprint(w, "not text")
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, strings.Repeat("abc", 8<<10))
	}))
	t.Cleanup(server.Close)
	page, err := retrieveWebSource(context.Background(), "large", server.URL+"/large")
	if err != nil || !strings.Contains(page.Context, "[Preview truncated.]") || len(page.Context) >= 16<<10 {
		t.Fatalf("oversized preview returned %d context bytes: %v", len(page.Context), err)
	}
	if _, err := retrieveWebSource(context.Background(), "binary", server.URL+"/binary"); err == nil {
		t.Fatal("binary source was accepted as text")
	}
}
