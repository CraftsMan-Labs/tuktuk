package main

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/engine"
	"tuktuk/internal/model"
)

func TestModelCLIPreviewsBoundRetryBeforeDispatch(t *testing.T) {
	binding := strings.Repeat("a", 64)
	var changed atomic.Bool
	var catalogs, dispatches atomic.Int32
	requests := make(chan engine.ModelRequest, 1)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer operator" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/runs/run":
			fmt.Fprintf(w, `{"tasks":[{"id":"child","state":"waiting","phase":"model","model":{
				"seq":7,"account":"lab","model":"demo","prompt":"Draft\n\u001b[2J","binding":%q,
				"warning":"Retry may result in duplicate billing."}}]}`, binding)
		case "GET /api/models":
			catalogs.Add(1)
			current := binding
			if changed.Load() {
				current = strings.Repeat("c", 64)
			}
			json.MarshalWrite(w, []model.Account{{
				Account: "lab", Mode: "chatgpt", Identity: "opaque-user/workspace", URL: "https://api.openai.com/v1",
				Models: []string{"demo"}, Labels: map[string]string{"demo": "Demo model"}, Binding: current, Status: "ready",
			}})
		case "POST /api/runs/run/model":
			dispatches.Add(1)
			var command engine.ModelRequest
			if err := json.UnmarshalRead(r.Body, &command); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			select {
			case requests <- command:
			default:
			}
			fmt.Fprint(w, `{"status":"completed"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer endpoint.Close()
	c := client{url: endpoint.URL, secret: "operator"}
	var preview strings.Builder
	if err := c.model([]string{"run", "child", "7", strings.Repeat("b", 64)}, strings.NewReader("yes\n"), &preview); err == nil {
		t.Fatal("retry accepted a different binding")
	}
	if catalogs.Load() != 0 || dispatches.Load() != 0 || preview.Len() != 0 {
		t.Fatal("stale retry performed discovery, rendered a preview or dispatched")
	}

	args := []string{"run", "child", "7", binding}
	changed.Store(true)
	if err := c.model(args, strings.NewReader("yes\n"), &preview); err == nil || dispatches.Load() != 0 || preview.Len() != 0 {
		t.Fatalf("changed catalog binding was previewed or dispatched: %v", err)
	}
	changed.Store(false)
	if err := c.model(args, strings.NewReader("no\nyes\n"), &preview); err == nil || dispatches.Load() != 0 {
		t.Fatalf("declined model request was dispatched: %v", err)
	}
	shown := preview.String()
	for _, want := range []string{`Account: "lab"`, `Provider: OpenAI (Sign in with ChatGPT)`, `Identity: "opaque-user/workspace"`,
		`Destination: "https://api.openai.com/v1/responses"`, `Model: "demo" ("Demo model")`, `Billing: ChatGPT plan usage`,
		`"Draft\n\x1b[2J"`, `Retry may result in duplicate billing.`} {
		if !strings.Contains(shown, want) {
			t.Errorf("preview is missing %q: %s", want, shown)
		}
	}
	if strings.ContainsRune(shown, '\x1b') {
		t.Fatal("preview contains an unescaped terminal command")
	}

	preview.Reset()
	if err := c.model(args, strings.NewReader("yes\n"), &preview); err != nil {
		t.Fatal(err)
	}
	select {
	case command := <-requests:
		if dispatches.Load() != 1 || command.TaskID != "child" || command.Seq != 7 || command.Binding != binding || len(command.CommandID) != 32 {
			t.Fatalf("wrong approved request: %+v", command)
		}
	default:
		t.Fatal("approved request was not dispatched")
	}
}

func TestModelCLILogoutReportsUnconfirmedRevocation(t *testing.T) {
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "private upstream diagnostic", http.StatusBadGateway)
	}))
	defer endpoint.Close()
	c := client{url: endpoint.URL, secret: "operator"}
	err := c.models([]string{"logout", "lab"})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "signed out locally") ||
		!strings.Contains(err.Error(), "revocation was not confirmed") ||
		!strings.Contains(err.Error(), "ChatGPT Settings") || strings.Contains(err.Error(), "private upstream diagnostic") {
		t.Fatalf("logout should report safe remediation, not the upstream diagnostic: %v", err)
	}
}
