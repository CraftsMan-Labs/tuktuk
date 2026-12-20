package server

import (
	"bufio"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
)

func TestChatModelStreaming(t *testing.T) {
	for _, mode := range []string{"complete", "incomplete", "disconnect", "audit failure", "JSON fallback", "ordinary JSON"} {
		t.Run(mode, func(t *testing.T) { testChatModelStreaming(t, mode) })
	}
}

func testChatModelStreaming(t *testing.T, mode string) {
	t.Helper()
	wantStream := mode != "ordinary JSON"
	providerJSON := mode == "JSON fallback" || !wantStream
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	var posts atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/models":
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
		case "POST /v1/responses":
			posts.Add(1)
			var body struct {
				Stream bool `json:"stream"`
			}
			if err := json.UnmarshalRead(r.Body, &body); err != nil || body.Stream != wantStream {
				t.Errorf("provider stream opt-in = %t, want %t; %v", body.Stream, wantStream, err)
			}
			if providerJSON {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"live reply"}]}]}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"live\"}\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-released:
			case <-r.Context().Done():
				return
			}
			if mode != "incomplete" {
				io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\" reply\"}\n\ndata: {\"type\":\"response.completed\"}\n\n")
			}
		default:
			t.Errorf("unexpected provider operation: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer provider.Close()
	defer release()

	root := contractHome(t)
	config := fmt.Sprintf(`{"profile":"local","accounts":{"lab":{"mode":"local","url":%q,"models":["demo"]}}}`, provider.URL+"/v1")
	if err := home.Atomic(root, "models.json", []byte(config)); err != nil {
		t.Fatal(err)
	}
	const secret = "operator-code"
	h, e := contractHandler(t, root, secret)
	call := func(method, path, body string, out any) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+secret)
		w := contractResponse(t, h, r, http.StatusOK)
		if w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("expected ordinary JSON for %s, got %s", path, w.Header().Get("Content-Type"))
		}
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	var catalog []model.Account
	call("GET", "/api/v1/models", "", &catalog)
	if len(catalog) != 1 || catalog[0].Binding == "" {
		t.Fatalf("missing binding: %+v", catalog)
	}
	var preview engine.View
	call("POST", "/api/v1/chat?summary=1", `{"commandId":"chat","account":"lab","model":"demo","prompt":"[\"hello\"]"}`, &preview)
	task := preview.Tasks[0]
	path := "/api/v1/runs/" + preview.ID + "/model?summary=1"
	if wantStream {
		path += "&stream=1"
	}
	body := fmt.Sprintf(`{"taskId":%q,"seq":%d,"binding":%q,"commandId":"allow"}`, task.ID, task.Model.Seq, catalog[0].Binding)

	var final engine.View
	if providerJSON {
		call("POST", path, body, &final)
	} else {
		api := httptest.NewServer(h)
		defer func() { release(); api.Close() }()
		client := api.Client()
		client.Timeout = 3 * time.Second
		req, err := http.NewRequestWithContext(t.Context(), "POST", api.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set("Authorization", "Bearer "+secret)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "application/x-ndjson" {
			t.Fatal(res.Status, res.Header)
		}
		type frame struct {
			Delta string       `json:"delta"`
			View  *engine.View `json:"view"`
			Error string       `json:"error"`
		}
		lines := bufio.NewScanner(res.Body)
		next := func() frame {
			t.Helper()
			var item frame
			if !lines.Scan() {
				t.Fatalf("missing NDJSON record: %v", lines.Err())
			}
			if err := json.Unmarshal(lines.Bytes(), &item); err != nil {
				t.Fatal(err)
			}
			return item
		}
		if first := next(); first.Delta != "live" || first.View != nil || first.Error != "" {
			t.Fatalf("unexpected provisional frame: %+v", first)
		}
		pending, _, err := e.Snapshot(preview.ID, 0)
		if err != nil || pending.Status == "completed" || pending.Tasks[0].Output != nil {
			t.Fatalf("unconfirmed text was recorded: %+v (%v)", pending, err)
		}
		if mode == "disconnect" {
			res.Body.Close()
		} else if mode == "audit failure" {
			if err := root.Remove("audit-head.json"); err != nil {
				t.Fatal(err)
			}
		}
		release()
		if mode != "disconnect" {
			if mode != "incomplete" {
				if part := next(); part.Delta != " reply" || part.View != nil || part.Error != "" {
					t.Fatalf("unexpected second delta: %+v", part)
				}
			}
			last := next()
			if mode == "audit failure" {
				if last.View != nil || last.Delta != "" || !strings.Contains(last.Error, "audit unavailable") {
					t.Fatalf("unaudited terminal response: %+v", last)
				}
				final, _, err = e.Snapshot(preview.ID, 0)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				if last.View == nil || last.Delta != "" || last.Error != "" {
					t.Fatalf("missing terminal view: %+v", last)
				}
				final = *last.View
			}
			if lines.Scan() || lines.Err() != nil {
				t.Fatalf("expected stream EOF, got %s (%v)", lines.Text(), lines.Err())
			}
		}
	}

	if mode != "audit failure" {
		// The same command joins or returns its result without replaying deltas
		// or making a second provider request, even after transport loss.
		var replay engine.View
		call("POST", path, body, &replay)
		if mode == "disconnect" {
			final = replay
		} else if replay.LastSeq != final.LastSeq || replay.Status != final.Status {
			t.Fatalf("replay changed the committed result: %+v", replay)
		}
	}
	out := final.Tasks[0].Output
	if mode == "incomplete" {
		if final.Status == "completed" || out != nil || !strings.Contains(final.Tasks[0].Model.Warning, "duplicate billing") {
			t.Fatalf("incomplete output was not kept uncertain: %+v", final)
		}
	} else if final.Status != "completed" || out == nil || *out != "live reply" {
		t.Fatalf("lost confirmed output: %+v", final)
	}
	if posts.Load() != 1 {
		t.Fatalf("provider received %d calls, want one", posts.Load())
	}
}
