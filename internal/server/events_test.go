package server

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/store"
)

// Block the first flush until the test commits a suffix while the reader is behind.
type pausedStream struct {
	*httptest.ResponseRecorder
	ctx     context.Context
	flushed chan struct{}
	resume  chan struct{}
}

func (w *pausedStream) Flush() {
	w.ResponseRecorder.Flush()
	if w.flushed != nil {
		close(w.flushed)
		w.flushed = nil
		select {
		case <-w.resume:
		case <-w.ctx.Done():
		}
	}
}

func assertSuffix(t *testing.T, response *httptest.ResponseRecorder, events []store.Event) {
	t.Helper()
	var expected strings.Builder
	for _, event := range events {
		b, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&expected, "id: %d\ndata: %s\n\n", event.Seq, b)
	}
	if response.Code != 200 || response.Header().Get("Content-Type") != "text/event-stream" || response.Body.String() != expected.String() {
		t.Fatalf("SSE status %d, body %q; want %q", response.Code, response.Body.String(), expected.String())
	}
}

func TestEventSuffix(t *testing.T) {
	for _, name := range []string{"reconnect", "fault-after-commit", "missing-journal"} {
		t.Run(name, func(t *testing.T) {
			root, err := home.Open(t.TempDir() + "/state")
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			secret := home.Token(32)
			handler, _, err := newHandler(t.Context(), root, host, secret)
			if err != nil {
				t.Fatal(err)
			}
			const twoApprovals = `{"version":1,"id":"review","start":"gate","steps":[{"id":"gate","type":"approval","prompt":"Proceed?","onApprove":"next"},{"id":"next","type":"approval","prompt":"Continue?","onApprove":"end"},{"id":"end","type":"end"}]}`
			if err := home.Atomic(root, "workflows/review.json", []byte(twoApprovals)); err != nil {
				t.Fatal(err)
			}
			request := func(ctx context.Context, method, path, body string) *http.Request {
				r := httptest.NewRequestWithContext(ctx, method, origin+"/api/"+path, strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer "+secret)
				return r
			}
			post := func(path, body string, status int) engine.View {
				t.Helper()
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, request(t.Context(), "POST", path, body))
				if w.Code != status {
					t.Fatalf("%s: status %d, want %d: %s", path, w.Code, status, w.Body)
				}
				var v engine.View
				if status == 200 {
					if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
						t.Fatal(err)
					}
				}
				return v
			}
			v := post("runs", `{"planId":"review","commandId":"start","input":{}}`, 200)
			path := "runs/" + v.ID
			decide := func(step string, seq, status int) engine.View {
				t.Helper()
				return post(path+"/decision", fmt.Sprintf(`{"runId":%q,"stepId":%q,"approvalSeq":%d,"decision":"approve","commandId":%q}`, v.ID, step, seq, step), status)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			flushed, resume, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
			slow := &pausedStream{httptest.NewRecorder(), ctx, flushed, resume}
			go func() {
				defer close(stopped)
				handler.ServeHTTP(slow, request(ctx, "GET", path+"/events?after=1", ""))
			}()
			defer func() { cancel(); <-stopped }()
			select {
			case <-flushed:
			case <-stopped:
				t.Fatal("stream closed before the first flush")
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			committed := decide("gate", 2, 200)
			journal := path + "/events.jsonl"
			switch name {
			case "missing-journal":
				if err := root.Rename(journal, journal+".saved"); err != nil {
					t.Fatal(err)
				}
				decide("next", 4, 500)
			case "fault-after-commit":
				// A torn tail prevents further append but leaves the committed
				// prefix readable by a slow subscriber.
				f, err := root.OpenFile(journal, os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, writeErr := f.WriteString(`{"seq":999`)
				closeErr := f.Close()
				if writeErr != nil || closeErr != nil {
					t.Fatalf("writing torn tail: write=%v close=%v", writeErr, closeErr)
				}
				decide("next", 4, 500)
			default:
				committed = decide("next", 4, 200)
			}
			close(resume)
			select {
			case <-stopped:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if name == "missing-journal" {
				// Already-delivered events remain valid. Never claim newly
				// requested bytes after their source became unavailable.
				assertSuffix(t, slow.ResponseRecorder, v.Events[1:])
				for _, suffix := range []string{"?after=2&limit=1", "/events?after=2"} {
					w := httptest.NewRecorder()
					handler.ServeHTTP(w, request(ctx, "GET", path+suffix, ""))
					if w.Code != 500 || w.Body.String() != "Internal Server Error\n" {
						t.Errorf("missing journal %s: got status %d body %q", suffix, w.Code, w.Body.String())
					}
				}
				return
			}
			assertSuffix(t, slow.ResponseRecorder, committed.Events[1:])
			if name == "fault-after-commit" {
				return
			}

			for _, tc := range []struct {
				after, last string
				cursor      int
			}{
				{"1", "4", 4}, // EventSource reconnects without changing its URL.
				{"4", "1", 4}, // A stale header cannot rewind an explicit cursor.
				{"0", "6", 6}, // Fully caught up at the terminal event.
				{"7", "", -1},
				{"2", "-1", -1},
				{"invalid", "2", -1},
			} {
				r := request(ctx, "GET", path+"/events?after="+tc.after, "")
				r.Header.Set("Last-Event-ID", tc.last)
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if tc.cursor >= 0 {
					assertSuffix(t, w, committed.Events[tc.cursor:])
				} else if w.Code != 400 {
					t.Errorf("after=%q, Last-Event-ID=%q: status %d, want 400", tc.after, tc.last, w.Code)
				}
			}
		})
	}
}

type pageFlushes struct {
	*httptest.ResponseRecorder
	offsets []int
}

func (w *pageFlushes) Flush() {
	w.offsets = append(w.offsets, w.Body.Len())
	w.ResponseRecorder.Flush()
}

func TestRunHistoryPaging(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	secret := home.Token(32)
	handler, _, err := newHandler(t.Context(), root, host, secret)
	if err != nil {
		t.Fatal(err)
	}
	const gates = 40
	var workflow strings.Builder
	workflow.WriteString(`{"version":1,"id":"long","start":"gate0","steps":[`)
	for i := range gates {
		fmt.Fprintf(&workflow, `{"id":"gate%d","type":"approval","prompt":"Proceed?","onApprove":"gate%d"},`, i, i+1)
	}
	fmt.Fprintf(&workflow, `{"id":"gate%d","type":"end"}]}`, gates)
	if err := home.Atomic(root, "workflows/long.json", []byte(workflow.String())); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string) *http.Request {
		r := httptest.NewRequestWithContext(t.Context(), method, origin+"/api/"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+secret)
		return r
	}
	view := func(method, path, body string) engine.View {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(method, path, body))
		if w.Code != 200 {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		var v engine.View
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	run := view("POST", "runs", `{"planId":"long","commandId":"start","input":{}}`)
	path := "runs/" + run.ID
	firstSeq := run.LastSeq
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	flushed, resume, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	slow := &pausedStream{httptest.NewRecorder(), ctx, flushed, resume}
	go func() {
		defer close(stopped)
		handler.ServeHTTP(slow, request("GET", fmt.Sprintf("%s/events?notify=1&after=%d", path, firstSeq), "").WithContext(ctx))
	}()
	defer func() { cancel(); <-stopped }()
	select {
	case <-flushed:
	case <-stopped:
		t.Fatal("caught-up live wake-up stream closed before waiting")
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for i := range gates {
		if run.Approval == nil {
			t.Fatalf("missing approval for gate %d", i)
		}
		run = view("POST", path+"/decision", fmt.Sprintf(`{"runId":%q,"stepId":%q,"approvalSeq":%d,"decision":"approve","commandId":"decision%d"}`, run.ID, run.Approval.StepID, run.Approval.ApprovalSeq, i))
	}
	full := view("GET", path, "")
	if full.Status != "completed" || full.LastSeq != len(full.Events) || full.LastSeq <= 64 {
		t.Fatalf("expected a terminal multi-page history, got status=%s seq=%d events=%d", full.Status, full.LastSeq, len(full.Events))
	}
	close(resume)
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if want := "data: {}\n\n"; slow.Body.String() != want {
		t.Fatalf("wake-up should coalesce the committed suffix without advancing a cursor: got %q, want %q", slow.Body.String(), want)
	}

	for _, cursor := range []struct{ after, limit int }{{0, 1}, {1, 64}, {64, 128}, {full.LastSeq, 1}} {
		page := view("GET", fmt.Sprintf("%s?after=%d&limit=%d", path, cursor.after, cursor.limit), "")
		want := full.Events[cursor.after:min(full.LastSeq, cursor.after+cursor.limit)]
		if page.LastSeq != full.LastSeq || page.Status != full.Status || page.Task.State != full.Task.State || len(page.Events) != len(want) {
			t.Fatalf("page after %d limit %d: seq=%d status=%s events=%d", cursor.after, cursor.limit, page.LastSeq, page.Status, len(page.Events))
		}
		for i, event := range page.Events {
			if event.Seq != want[i].Seq || event.Hash != want[i].Hash {
				t.Fatalf("page after %d returned the wrong event at offset %d", cursor.after, i)
			}
		}
	}
	for _, query := range []string{"after=-1", "after=999", "after=", "after=0&after=1", "after=%zz", "limit=0", "limit=129", "limit=bad"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request("GET", path+"?"+query, ""))
		if w.Code != 400 {
			t.Errorf("query %q: status %d, want 400", query, w.Code)
		}
	}

	stream := &pageFlushes{ResponseRecorder: httptest.NewRecorder()}
	handler.ServeHTTP(stream, request("GET", path+"/events", ""))
	assertSuffix(t, stream.ResponseRecorder, full.Events)
	if len(stream.offsets) < 2 || strings.Count(stream.Body.String()[:stream.offsets[0]], "data: ") > 64 {
		t.Fatalf("terminal legacy history did not stream in bounded pages: flush offsets %v", stream.offsets)
	}
	done := httptest.NewRecorder()
	handler.ServeHTTP(done, request("GET", fmt.Sprintf("%s/events?notify=1&after=%d", path, full.LastSeq), ""))
	if done.Code != http.StatusNoContent || done.Body.Len() != 0 {
		t.Fatalf("caught-up terminal notification: got status %d body %q", done.Code, done.Body.String())
	}
}
