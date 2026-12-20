package server

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/store"
)

func effectHome(t *testing.T, receiver string) *os.Root {
	t.Helper()
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	if err := home.Dir(root, "workflows"); err != nil {
		t.Fatal(err)
	}
	const workflow = `{"version":1,"id":"notify","start":"send","steps":[{"id":"send","type":"effect","action":"notify","body":{"case":42},"next":"end"},{"id":"end","type":"end"}]}`
	if err := home.Atomic(root, "workflows/notify.json", []byte(workflow)); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`{"notify":{"url":%q,"strategy":"manual"}}`, receiver+"/notify")
	if err := home.Atomic(root, "effects.json", []byte(config)); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestResolveEffectAPI(t *testing.T) {
	var writes atomic.Int32
	const receiverResponse = "private synthetic receiver response"
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, receiverResponse)
	}))
	defer receiver.Close()
	root := effectHome(t, receiver.URL)
	secret := home.Token(32)
	handler, _, err := newHandler(t.Context(), root, host, secret)
	if err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	call := func(code int, url, from, body string, bearer bool) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, url, strings.NewReader(body))
		if from != "" {
			r.Header.Set("Origin", from)
		}
		if bearer {
			r.Header.Set("Authorization", "Bearer "+secret)
		} else if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s: got %d, want %d: %s", url, w.Code, code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), receiverResponse) {
			t.Fatal("receiver response leaked into the API")
		}
		return w
	}
	const apiURL = origin + "/api"
	call(401, apiURL+"/runs/unknown/resolve", origin, `{}`, false)
	cookie = call(204, apiURL+"/login", origin, fmt.Sprintf(`{"code":%q}`, secret), false).Result().Cookies()[0]
	readView := func(w *httptest.ResponseRecorder) engine.View {
		t.Helper()
		var v engine.View
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct{ resolution, status string }{{"applied", "completed"}, {"notApplied", "failed"}} {
		v := readView(call(200, apiURL+"/runs", origin, fmt.Sprintf(`{"planId":"notify","commandId":%q,"input":{}}`, tc.resolution), false))
		if v.Status != "pending" || v.Task.Phase != "reconcile" || v.Task.Effect == nil || v.Task.IntentSeq <= 1 {
			t.Fatalf("expected unresolved effect, got %+v", v)
		}
		path := "/api/runs/" + v.ID + "/resolve"
		body := func(seq int, resolution string) string {
			return fmt.Sprintf(`{"taskId":%q,"intentSeq":%d,"resolution":%q,"commandId":"resolve"}`, v.Task.ID, seq, resolution)
		}
		request := body(v.Task.IntentSeq, tc.resolution)
		call(403, origin+path, "", request, false)
		call(403, origin+path, "http://example.org", request, true)
		call(403, "http://example.org"+path, "", request, true)
		call(400, origin+path, origin, body(v.Task.IntentSeq, "reject"), false)
		call(400, origin+path, origin, strings.TrimSuffix(request, "}")+`,"actor":"admin"}`, false)
		call(409, origin+path, origin, body(v.Task.IntentSeq-1, tc.resolution), false)
		from, bearer := origin, false
		if tc.resolution == "notApplied" {
			from, bearer = "", true
		}
		resolved := readView(call(200, origin+path, from, request, bearer))
		if resolved.Status != tc.status || resolved.Task.Effect != nil || resolved.Task.IntentSeq != 0 {
			t.Fatalf("%s did not clear the intent: %+v", tc.resolution, resolved)
		}
		call(409, origin+path, origin, request, false)
	}
	if got := writes.Load(); got != 2 {
		t.Fatalf("got %d external writes for two started runs; resolving must not resend", got)
	}
}

func TestShutdownInterruptsEffectAndDrainsBeforeUnlock(t *testing.T) {
	entered := make(chan struct{})
	aborted := make(chan struct{})
	release := make(chan struct{})
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(entered)
		select {
		case <-r.Context().Done():
			close(aborted)
		case <-release:
		}
	}))
	defer receiver.Close()
	defer close(release)
	root := effectHome(t, receiver.URL)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var serveErr error
	go func() {
		defer close(done)
		serveErr = Serve(ctx, root)
	}()
	defer func() {
		cancel()
		// A held request body is closed by its later defer before this join.
		<-done
	}()
	deadline, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	wait := func(what string, condition func() bool) {
		t.Helper()
		for !condition() {
			select {
			case <-ticker.C:
			case <-deadline.Done():
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	var address []byte
	wait("server address", func() bool {
		var err error
		address, err = home.Read(root, "address", 64)
		return err == nil
	})
	secret, err := home.Read(root, "secret", 64)
	if err != nil {
		t.Fatal(err)
	}
	r, err := http.NewRequestWithContext(deadline, http.MethodPost, "http://"+string(address)+"/api/runs", strings.NewReader(`{"planId":"notify","commandId":"start","input":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+string(secret))
	started := make(chan error, 1)
	go func() {
		response, err := http.DefaultClient.Do(r)
		if err == nil {
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				err = errors.New(response.Status)
			} else {
				_, err = io.Copy(io.Discard, response.Body)
			}
		}
		started <- err
	}()
	select {
	case <-entered:
	case err := <-started:
		t.Fatalf("start returned before receiver saw the request: %v", err)
	case <-deadline.Done():
		t.Fatal("external write did not start")
	}
	// Hold a different, already accepted HTTP handler open. Its body has not
	// been decoded and it must not admit a run after shutdown begins.
	conn, err := (&net.Dialer{}).DialContext(deadline, "tcp4", string(address))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	const queued = `{"planId":"notify","commandId":"late","input":{}}`
	if _, err := fmt.Fprintf(conn, "POST /api/runs HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\nExpect: 100-continue\r\n\r\n", address, secret, len(queued)); err != nil {
		t.Fatal(err)
	}
	held := bufio.NewReader(conn)
	response, err := http.ReadResponse(held, nil)
	if err != nil || response.StatusCode != http.StatusContinue {
		t.Fatalf("server did not accept the held request body: %v, %v", response, err)
	}
	response.Body.Close()
	cancel()
	wait("closed server listener", func() bool {
		conn, err := net.DialTimeout("tcp4", string(address), 50*time.Millisecond)
		if err == nil {
			conn.Close()
		}
		return errors.Is(err, syscall.ECONNREFUSED)
	})
	select {
	case <-aborted:
	case <-deadline.Done():
		t.Fatal("shutdown did not cancel the receiver request")
	}
	lock, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("home lock released before HTTP drain: %v", err)
	}
	if _, err := io.WriteString(conn, queued); err != nil {
		t.Fatal(err)
	}
	response, err = http.ReadResponse(held, nil)
	if err != nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("held request was not rejected on shutdown: %v, %v", response, err)
	}
	response.Body.Close()
	select {
	case <-done:
		if serveErr != nil {
			t.Fatal(serveErr)
		}
	case <-deadline.Done():
		t.Fatal("server did not shut down after the handler drained")
	}
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("home remains locked after shutdown: %v", err)
	}
	// Load the journal without engine recovery so recovery cannot hide a lost acknowledgement.
	logs, err := store.Load(root)
	if err != nil || len(logs) != 1 {
		t.Fatalf("expected a committed run: %v, %v", logs, err)
	}
	for _, events := range logs {
		terminal := ""
		for _, event := range events {
			var c struct {
				Kind string `json:"kind"`
			}
			if err := json.Unmarshal(event.Payload, &c); err != nil {
				t.Fatal(err)
			}
			if c.Kind == "effect.accepted" || c.Kind == "effect.uncertain" {
				terminal = c.Kind
			}
		}
		if terminal != "effect.uncertain" {
			t.Fatalf("shutdown did not preserve uncertainty, got %q", terminal)
		}
	}
}
