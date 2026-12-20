package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/policy"
)

func TestClientDisconnectDoesNotStopEffect(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(entered)
		select {
		case <-release:
			w.WriteHeader(http.StatusNoContent)
		case <-r.Context().Done():
		}
	}))
	defer receiver.Close()
	root := effectHome(t, receiver.URL)
	serviceCtx, stopService := context.WithCancel(t.Context())
	defer stopService()
	front := httptest.NewUnstartedServer(nil)
	handler, e, err := newHandler(serviceCtx, root, front.Listener.Addr().String(), "operator")
	if err != nil {
		front.Close()
		t.Fatal(err)
	}
	defer func() {
		stopService()
		e.Stop()
		e.Wait()
		if handler.watchDone != nil {
			<-handler.watchDone
		}
	}()
	disconnected := make(chan struct{})
	front.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		context.AfterFunc(r.Context(), func() { close(disconnected) })
		handler.ServeHTTP(w, r)
	})
	front.Start()
	defer front.Close()
	defer unblock()

	deadline, done := context.WithTimeout(t.Context(), 2*time.Second)
	defer done()
	clientCtx, disconnect := context.WithCancel(deadline)
	defer disconnect()
	req, err := http.NewRequestWithContext(clientCtx, http.MethodPost, front.URL+"/api/runs", strings.NewReader(`{"planId":"notify","commandId":"start","input":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer operator")
	clientDone := make(chan error, 1)
	go func() {
		resp, err := front.Client().Do(req)
		if err == nil {
			resp.Body.Close()
		}
		clientDone <- err
	}()
	select {
	case <-entered:
	case err := <-clientDone:
		t.Fatalf("request ended before dispatch: %v", err)
	case <-deadline.Done():
		t.Fatal("effect was not dispatched")
	}
	disconnect()
	select {
	case err := <-clientDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("client was not disconnected: %v", err)
		}
	case <-deadline.Done():
		t.Fatal("client did not disconnect")
	}
	select {
	case <-disconnected:
	case <-deadline.Done():
		t.Fatal("server did not observe the client disconnect")
	}
	unblock()
	id := e.List()[0].ID
	for {
		v, changed, err := e.Snapshot(id, 0)
		if err != nil {
			t.Fatal(err)
		}
		if v.Status == "completed" {
			break
		}
		if v.Task.Phase == "reconcile" {
			t.Fatal("client disconnect interrupted the effect")
		}
		select {
		case <-changed:
		case <-deadline.Done():
			t.Fatal("effect did not finish after disconnect")
		}
	}
}

func TestShutdownInterruptsStartupRecovery(t *testing.T) {
	checking := make(chan struct{})
	aborted := make(chan struct{})
	release := make(chan struct{})
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		close(checking)
		select {
		case <-r.Context().Done():
			close(aborted)
		case <-release:
		}
	}))
	defer receiver.Close()
	defer close(release)
	root := effectHome(t, receiver.URL)
	if err := home.Atomic(root, "effects.json", []byte(fmt.Sprintf(`{"notify":{"url":%q,"strategy":"verify"}}`, receiver.URL+"/notify"))); err != nil {
		t.Fatal(err)
	}
	e, err := engine.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.Start(policy.Operator, engine.Start{PlanID: "notify", CommandID: "initial", Input: []byte(`{}`)})
	e.Stop()
	e.Wait()
	if err != nil || v.Status != "completed" {
		t.Fatalf("could not record the reference effect: %v, %v", v.Status, err)
	}
	// Restore a valid prefix containing only creation and the pinned intent.
	journal := "runs/" + v.ID + "/events.jsonl"
	data, err := root.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.SplitN(data, []byte{'\n'}, 3)
	if len(lines) != 3 || !bytes.Contains(lines[1], []byte(`"kind":"effect.intent"`)) {
		t.Fatal("missing effect intent in the expected prefix")
	}
	if err := home.Atomic(root, journal, data[:len(lines[0])+len(lines[1])+2]); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	var serveErr error
	go func() {
		defer close(finished)
		serveErr = Serve(ctx, root)
	}()
	defer func() {
		cancel()
		<-finished
	}()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-checking:
	case <-finished:
		t.Fatalf("startup returned before verification: %v", serveErr)
	case <-timer.C:
		t.Fatal("startup did not try to verify the old effect")
	}
	if _, err := root.Stat("address"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("listener published before recovery finished: %v", err)
	}
	cancel()
	select {
	case <-aborted:
	case <-timer.C:
		t.Fatal("startup verification was not interrupted")
	}
	select {
	case <-finished:
		if serveErr != nil {
			t.Fatal(serveErr)
		}
	case <-timer.C:
		t.Fatal("shutdown did not finish during recovery")
	}
	data, err = root.ReadFile(journal)
	if err != nil || !bytes.Contains(data, []byte(`"kind":"effect.uncertain"`)) {
		t.Fatalf("startup interruption lost the uncertain result: %v", err)
	}
}
