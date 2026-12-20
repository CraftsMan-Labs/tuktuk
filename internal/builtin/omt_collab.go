package builtin

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"tuktuk/internal/home"
)

const (
	collabFile       = "omt-collab-recordings.json"
	collabInviteLead = "tuk-invite-"
	collabLifetime   = time.Hour
	collabRoomLimit  = 8
	collabGuestLimit = 32
	collabFrameLimit = 96
	collabTextLimit  = 2048
	collabDiskLimit  = 64 << 10 // home.ReadPrivateConfig's limit
	collabBatch      = 12
)

var (
	ErrCollabDenied = errors.New("invitation unavailable, expired or revoked")
	ErrCollabView   = errors.New("this invitation is read-only")
	ErrCollabFull   = errors.New("collaboration limit reached; close a room, revoke an invitation, or stop and delete an old recording")
	ErrCollabStale  = errors.New("shared room changed; refresh before sending again")
)

var collabPlugin = Plugin{
	ID:          "omt-collab",
	Title:       "Collaboration",
	Permission:  "create live shared rooms, issue scoped guest invitations, and save explicitly started local recordings",
	Description: "Share reviewed excerpts and discuss them live, with revocable invitations and read-only playback.",
	Open:        collabPage,
	SetEnabled:  collabSetEnabled,
}

// Only recordings are durable. Rooms and invitations are service-lifetime
// capabilities; disabling this plugin or restarting the service destroys them.
var collabServices sync.Map // *os.Root -> *collabService

type collabService struct {
	mu         sync.Mutex
	closed     bool
	root       *os.Root
	rooms      map[string]*collabRoom
	invites    map[string]collabInvite
	recordings map[string]*collabRecording
	loadErr    error
}

type collabRoom struct {
	id        string
	title     string
	revision  uint64
	recording string
	messages  []CollabFrame
	commands  map[string]collabCommand
}

type collabInvite struct {
	id, target, role string
	expires          time.Time
}

type collabCommand struct {
	sender, text, kind string
	revision, seq      uint64
}

type CollabFrame struct {
	Seq  uint64    `json:"seq"`
	At   time.Time `json:"at"`
	From string    `json:"from"`
	Kind string    `json:"kind"`
	Text string    `json:"text"`
}

type collabRecording struct {
	Title   string        `json:"title"`
	Started time.Time     `json:"started"`
	Frames  []CollabFrame `json:"frames"`
}

type collabDisk struct {
	Version    int                         `json:"version"`
	Recordings map[string]*collabRecording `json:"recordings"`
}

type CollabSnapshot struct {
	Title     string        `json:"title"`
	Role      string        `json:"role"`
	Replay    bool          `json:"replay"`
	Recording bool          `json:"recording"`
	Revision  uint64        `json:"revision"`
	Latest    uint64        `json:"latest"`
	Next      uint64        `json:"next"`
	Frames    []CollabFrame `json:"frames"`
}

func collabSetEnabled(h Host, enabled bool) {
	if enabled {
		s := &collabService{root: h.Root, rooms: make(map[string]*collabRoom), invites: make(map[string]collabInvite), recordings: make(map[string]*collabRecording)}
		s.loadErr = s.load()
		collabServices.Store(h.Root, s)
		return
	}
	if v, ok := collabServices.LoadAndDelete(h.Root); ok {
		s := v.(*collabService)
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
	}
}

func collabLock(root *os.Root) (*collabService, error) {
	v, ok := collabServices.Load(root)
	if !ok {
		return nil, ErrDisabled
	}
	s := v.(*collabService)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrDisabled
	}
	if s.loadErr != nil {
		s.mu.Unlock()
		return nil, s.loadErr
	}
	return s, nil
}

func collabHex(s string, length int) bool {
	if len(s) != length {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func collabValidText(s string, limit int, multiline bool) bool {
	if len(s) > limit || !utf8.ValidString(s) || strings.TrimSpace(s) == "" || strings.Contains(s, collabInviteLead) {
		return false
	}
	for _, c := range s {
		if unicode.Is(unicode.Bidi_Control, c) || (unicode.IsControl(c) && !(multiline && (c == '\n' || c == '\t'))) {
			return false
		}
	}
	return true
}

func (s *collabService) load() error {
	data, err := home.ReadPrivateConfig(s.root, collabFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var disk collabDisk
	if err != nil || json.Unmarshal(data, &disk, json.RejectUnknownMembers(true)) != nil || disk.Version != 1 || disk.Recordings == nil || len(disk.Recordings) > collabRoomLimit {
		return errors.New("invalid or unreadable " + collabFile)
	}
	for id, r := range disk.Recordings {
		if !collabHex(id, 32) || r == nil || !collabValidText(r.Title, 96, false) || r.Started.IsZero() || len(r.Frames) > collabFrameLimit {
			return errors.New("invalid collaboration recording")
		}
		for i, f := range r.Frames {
			if f.Seq != uint64(i+1) || f.At.IsZero() || !collabValidText(f.From, 64, false) || !collabValidText(f.Text, collabTextLimit, true) || (f.Kind != "message" && f.Kind != "excerpt") {
				return errors.New("invalid collaboration recording frame")
			}
		}
	}
	s.recordings = disk.Recordings
	return nil
}

func (s *collabService) save() error {
	data, err := json.Marshal(collabDisk{Version: 1, Recordings: s.recordings})
	if err != nil {
		return err
	}
	if len(data) > collabDiskLimit {
		return ErrCollabFull
	}
	if err := home.Atomic(s.root, collabFile, data); err != nil {
		// Atomic publish may have renamed before a directory sync failed.
		// Don't accept more effects against an uncertain archive state.
		s.loadErr = errors.New("cannot save collaboration recordings; restart to inspect the saved state")
		return s.loadErr
	}
	return nil
}

func (s *collabService) pruneInvites(now time.Time) {
	for token, i := range s.invites {
		if !now.Before(i.expires) {
			delete(s.invites, token)
		}
	}
}

func (s *collabService) revokeTarget(target string) {
	for token, i := range s.invites {
		if i.target == target {
			delete(s.invites, token)
		}
	}
}

func (s *collabService) guest(token string, now time.Time) (collabInvite, bool) {
	if !strings.HasPrefix(token, collabInviteLead) || !collabHex(token[len(collabInviteLead):], 64) {
		return collabInvite{}, false
	}
	i, ok := s.invites[token]
	if !ok || !now.Before(i.expires) {
		return collabInvite{}, false
	}
	return i, true
}

func (s *collabService) invitation(target, role string, now time.Time) (string, error) {
	s.pruneInvites(now)
	if len(s.invites) >= collabGuestLimit {
		return "", ErrCollabFull
	}
	token := collabInviteLead + home.Token(32)
	s.invites[token] = collabInvite{id: home.Token(8), target: target, role: role, expires: now.Add(collabLifetime)}
	return token, nil
}

func (s *collabService) post(r *collabRoom, revision uint64, command, sender, from, kind, text string, now time.Time) (uint64, error) {
	if !collabHex(command, 32) || !collabValidText(text, collabTextLimit, true) {
		return 0, ErrInvalid
	}
	if prior, ok := r.commands[command]; ok {
		if prior.sender == sender && prior.revision == revision && prior.text == text && prior.kind == kind {
			return prior.seq, nil
		}
		return 0, ErrCollabStale
	}
	if revision != r.revision {
		return 0, ErrCollabStale
	}
	if len(r.messages) >= collabFrameLimit {
		return 0, ErrCollabFull
	}
	seq := uint64(len(r.messages) + 1)
	f := CollabFrame{Seq: seq, At: now.UTC(), From: from, Kind: kind, Text: text}
	if r.recording != "" {
		recording := s.recordings[r.recording]
		prior := recording.Frames
		entry := f
		entry.Seq = uint64(len(prior) + 1)
		recording.Frames = append(prior, entry)
		if err := s.save(); err != nil {
			recording.Frames = prior
			return 0, err
		}
	}
	r.messages = append(r.messages, f)
	r.commands[command] = collabCommand{sender: sender, revision: revision, seq: seq, text: text, kind: kind}
	r.revision++
	return seq, nil
}

// CollabGuestSnapshot exposes only room frames or a published read-only replay.
// It does not route to, or authenticate, any operator API.
func CollabGuestSnapshot(root *os.Root, token string, after uint64) (CollabSnapshot, error) {
	s, err := collabLock(root)
	if err != nil {
		return CollabSnapshot{}, ErrCollabDenied
	}
	defer s.mu.Unlock()
	invite, ok := s.guest(token, time.Now())
	if !ok {
		return CollabSnapshot{}, ErrCollabDenied
	}
	var v CollabSnapshot
	var frames []CollabFrame
	if invite.role == "replay" {
		recording := s.recordings[invite.target]
		if recording == nil {
			return v, ErrCollabDenied
		}
		v.Title, v.Role, v.Replay, frames = recording.Title, "viewer", true, recording.Frames
	} else {
		r := s.rooms[invite.target]
		if r == nil {
			return v, ErrCollabDenied
		}
		v.Title, v.Role, v.Recording, v.Revision, frames = r.title, invite.role, r.recording != "", r.revision, r.messages
	}
	v.Latest = uint64(len(frames))
	if after > v.Latest {
		return CollabSnapshot{}, ErrInvalid
	}
	v.Next = min(after+collabBatch, v.Latest)
	v.Frames = slices.Clone(frames[after:v.Next])
	return v, nil
}

// CollabGuestSend can only post plain text to the invitation's bound room. It
// cannot run tools, dispatch a model, steer an agent, or approve a review.
func CollabGuestSend(root *os.Root, token string, revision uint64, command, text string) (uint64, error) {
	s, err := collabLock(root)
	if err != nil {
		return 0, ErrCollabDenied
	}
	defer s.mu.Unlock()
	now := time.Now()
	invite, ok := s.guest(token, now)
	if !ok {
		return 0, ErrCollabDenied
	}
	if invite.role != "controller" {
		return 0, ErrCollabView
	}
	r := s.rooms[invite.target]
	if r == nil {
		return 0, ErrCollabDenied
	}
	return s.post(r, revision, command, invite.id, "Controller "+invite.id[:8], "message", text, now)
}
