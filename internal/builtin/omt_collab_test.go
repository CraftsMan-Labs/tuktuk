package builtin

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"tuktuk/internal/home"
)

func collabTestHost(t *testing.T) Host {
	t.Helper()
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	h := Host{Root: root}
	collabPlugin.SetEnabled(h, true)
	t.Cleanup(func() {
		collabPlugin.SetEnabled(h, false)
		root.Close()
	})
	return h
}

func collabTestAction(t *testing.T, page Page, op string) Action {
	t.Helper()
	for _, a := range page.Actions {
		if a.Op == op {
			return a
		}
	}
	t.Fatalf("no %s action in %v", op, page.Actions)
	return Action{}
}

func collabTestRun(t *testing.T, h Host, op, key, text string) Page {
	t.Helper()
	p, err := collabPlugin.Open(t.Context(), h, Request{Op: op, Key: key, Input: text})
	if err != nil {
		t.Fatalf("%s: %v", op, err)
	}
	return p
}

func collabTestDo(t *testing.T, h Host, page Page, op, text string) Page {
	t.Helper()
	a := collabTestAction(t, page, op)
	return collabTestRun(t, h, op, a.Key, text)
}

func collabTestToken(t *testing.T, page Page) string {
	t.Helper()
	_, token, ok := strings.Cut(page.Text, "/collab#")
	if !ok {
		t.Fatal("no invitation in response")
	}
	token, _, _ = strings.Cut(token, "\n")
	return token
}

func TestCollabGuestRevisionAndRevocation(t *testing.T) {
	h := collabTestHost(t)
	room := collabTestRun(t, h, "create", "", "Planning room")
	viewerPage := collabTestDo(t, h, room, "viewer", "")
	viewer := collabTestToken(t, viewerPage)
	room = collabTestDo(t, h, viewerPage, "room", "")
	controllerPage := collabTestDo(t, h, room, "controller", "")
	controller := collabTestToken(t, controllerPage)
	room = collabTestDo(t, h, controllerPage, "room", "")
	var revoke Action
	for _, a := range room.Actions {
		if a.Op == "revoke" && strings.Contains(a.Label, "controller") {
			revoke = a
		}
	}
	v, err := CollabGuestSnapshot(h.Root, controller, 0)
	if err != nil || v.Role != "controller" || v.Latest != 0 {
		t.Fatalf("initial guest snapshot: %#v, %v", v, err)
	}
	cmd := home.Token(16)
	if _, err := CollabGuestSend(h.Root, viewer, v.Revision, cmd, "Do not post this"); !errors.Is(err, ErrCollabView) {
		t.Fatalf("viewer send error: %v", err)
	}
	for range 2 {
		if seq, err := CollabGuestSend(h.Root, controller, v.Revision, cmd, "Please check the boundary case"); seq != 1 || err != nil {
			t.Fatalf("send/retry: %d, %v", seq, err)
		}
	}
	if _, err := CollabGuestSend(h.Root, controller, v.Revision, cmd, "Different text"); !errors.Is(err, ErrCollabStale) {
		t.Fatalf("conflicting retry error: %v", err)
	}
	if _, err := CollabGuestSend(h.Root, controller, v.Revision, home.Token(16), "A stale draft"); !errors.Is(err, ErrCollabStale) {
		t.Fatalf("stale revision error: %v", err)
	}
	seen, err := CollabGuestSnapshot(h.Root, viewer, 0)
	if err != nil || len(seen.Frames) != 1 || seen.Frames[0].Text != "Please check the boundary case" || seen.Next != 1 {
		t.Fatalf("viewer snapshot: %#v, %v", seen, err)
	}
	// The revocation was reviewed before the controller posted. The new
	// message must not make the revocation stale.
	room = collabTestRun(t, h, revoke.Op, revoke.Key, "")
	if _, err := CollabGuestSnapshot(h.Root, controller, 0); !errors.Is(err, ErrCollabDenied) {
		t.Fatalf("revoked controller reconnected: %v", err)
	}
	if _, err := CollabGuestSend(h.Root, controller, v.Revision, cmd, "Please check the boundary case"); !errors.Is(err, ErrCollabDenied) {
		t.Fatalf("revoked controller retry error: %v", err)
	}
	collabTestDo(t, h, room, "close", "")
	if _, err := CollabGuestSnapshot(h.Root, viewer, 0); !errors.Is(err, ErrCollabDenied) {
		t.Fatalf("closed room still visible: %v", err)
	}
}

func TestCollabRecordingPlaybackDoesNotResumeRoom(t *testing.T) {
	h := collabTestHost(t)
	room := collabTestRun(t, h, "create", "", "Recorded discussion")
	room = collabTestDo(t, h, room, "post", "Before recording")
	room = collabTestDo(t, h, room, "record", "")
	viewerPage := collabTestDo(t, h, room, "viewer", "")
	viewer := collabTestToken(t, viewerPage)
	room = collabTestDo(t, h, viewerPage, "room", "")
	room = collabTestDo(t, h, room, "publish", "Redacted excerpt")
	room = collabTestDo(t, h, room, "stop-record", "")
	collabTestDo(t, h, room, "post", "After recording")

	collabPlugin.SetEnabled(h, false)
	if _, err := CollabGuestSnapshot(h.Root, viewer, 0); !errors.Is(err, ErrCollabDenied) {
		t.Fatalf("disabled room still visible: %v", err)
	}
	collabPlugin.SetEnabled(h, true)
	if _, err := CollabGuestSnapshot(h.Root, viewer, 0); !errors.Is(err, ErrCollabDenied) {
		t.Fatalf("old invitation worked after restart: %v", err)
	}
	info, err := h.Root.Stat(collabFile)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("recording file not private: %v, %v", info, err)
	}
	data, err := h.Root.ReadFile(collabFile)
	if err != nil || strings.Contains(string(data), viewer) || strings.Contains(string(data), "Before recording") || strings.Contains(string(data), "After recording") {
		t.Fatalf("recording retained unapproved data: %v", err)
	}
	index := collabTestRun(t, h, "open", "", "")
	replay := collabTestDo(t, h, index, "replay", "")
	shared := collabTestDo(t, h, replay, "publish-replay", "")
	token := collabTestToken(t, shared)
	snapshot, err := CollabGuestSnapshot(h.Root, token, 0)
	if err != nil || !snapshot.Replay || snapshot.Role != "viewer" || len(snapshot.Frames) != 1 || snapshot.Frames[0].Text != "Redacted excerpt" || snapshot.Frames[0].Kind != "excerpt" {
		t.Fatalf("replay changed recorded data: %#v, %v", snapshot, err)
	}
	if _, err := CollabGuestSend(h.Root, token, 0, home.Token(16), "Replay must not send"); !errors.Is(err, ErrCollabView) {
		t.Fatalf("published replay was not read-only: %v", err)
	}
	collabTestDo(t, h, replay, "delete", "")
	if _, err := CollabGuestSnapshot(h.Root, token, 0); !errors.Is(err, ErrCollabDenied) {
		t.Fatalf("deleted recording still visible: %v", err)
	}
}

func TestCollabExpiredGuestCannotRestoreAccess(t *testing.T) {
	h := collabTestHost(t)
	room := collabTestRun(t, h, "create", "", "Room")
	token := collabTestToken(t, collabTestDo(t, h, room, "controller", ""))
	s, err := collabLock(h.Root)
	if err != nil {
		t.Fatal(err)
	}
	i := s.invites[token]
	i.expires = time.Now().Add(-time.Second)
	s.invites[token] = i
	s.mu.Unlock()
	if _, err := CollabGuestSnapshot(h.Root, token, 0); !errors.Is(err, ErrCollabDenied) {
		t.Fatalf("expired invitation still visible: %v", err)
	}
	if _, err := CollabGuestSend(h.Root, token, 0, home.Token(16), "Expired send"); !errors.Is(err, ErrCollabDenied) {
		t.Fatalf("expired invitation sent message: %v", err)
	}
	if _, err := h.Root.Stat(collabFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("non-recorded room touched disk: %v", err)
	}
}
