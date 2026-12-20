package builtin

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"tuktuk/internal/home"
)

var memoryPlugin = Plugin{
	ID:          "memory",
	Title:       "Memory",
	Permission:  "memory:scoped",
	Description: "Read or change private notes only in operator-configured scopes and prepare notes for manual insertion into a draft.",
	Open:        openMemory,
}

const (
	memoryConfig    = "memory-scopes.json"
	memoryMaxScopes = 64
	memoryMaxNotes  = 64
	memoryMaxText   = 16 << 10
	memoryMaxStore  = 64 << 10
	memoryInitial   = "empty"
)

var (
	memoryScopeID = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)
	memoryToken   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	memoryInvalid = errors.New("invalid memory action")
	memoryBadText = errors.New("enter a nonempty UTF-8 note of at most 16 KiB without control characters other than tabs and newlines")
	memoryStale   = errors.New("memory changed; reopen the scope or note and try again")
	memoryStorage = errors.New("cannot access private memory notes; check that the notes file is intact and private")

	// The server holds an exclusive home lock across processes. Serialize the
	// policy snapshot, revision check and update within the serving process.
	memoryMu sync.Mutex
)

type memoryNote struct {
	Revision string `json:"revision"`
	Text     string `json:"text"`
}

type memoryStore struct {
	Revision string                `json:"revision"`
	Notes    map[string]memoryNote `json:"notes"`
}

func openMemory(ctx context.Context, host Host, req Request) (Page, error) {
	var write bool
	var parts int
	switch req.Op {
	case "open":
		if req.Key != "" {
			return Page{}, memoryInvalid
		}
	case "list", "search":
		parts = 1
	case "read":
		parts = 2
	case "draft":
		parts = 3
	case "create":
		parts, write = 2, true
	case "replace", "delete":
		parts, write = 3, true
	default:
		return Page{}, memoryInvalid
	}
	if len(req.Input) > memoryMaxText {
		return Page{}, memoryBadText
	}
	if req.Op != "create" && req.Op != "replace" && req.Op != "search" && req.Input != "" {
		return Page{}, memoryInvalid
	}
	var key []string
	if parts != 0 {
		key = strings.SplitN(req.Key, ":", 4)
		if len(key) != parts || !memoryScopeID.MatchString(key[0]) {
			return Page{}, memoryInvalid
		}
		if parts >= 2 && !memoryToken.MatchString(key[1]) && !(req.Op == "create" && key[1] == memoryInitial) {
			return Page{}, memoryInvalid
		}
		if parts == 3 && !memoryToken.MatchString(key[2]) {
			return Page{}, memoryInvalid
		}
	}

	memoryMu.Lock()
	defer memoryMu.Unlock()
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	scopes, err := memoryScopes(host.Root)
	if err != nil {
		return Page{}, err
	}
	if req.Op == "open" {
		return memoryScopePage(scopes), nil
	}
	scope := key[0]
	mode, ok := scopes[scope]
	if !ok {
		return Page{}, errors.New("memory scope is not available; check memory-scopes.json")
	}
	if write && mode != "write" {
		return Page{}, errors.New("memory scope is read-only")
	}

	file := "memory-notes-" + scope + ".json"
	store, err := loadMemory(host.Root, file)
	if err != nil {
		return Page{}, err
	}
	if req.Op == "search" {
		query := strings.ToLower(strings.TrimSpace(req.Input))
		if query == "" {
			return Page{}, memoryInvalid
		}
		for id, note := range store.Notes {
			if !strings.Contains(strings.ToLower(note.Text), query) {
				delete(store.Notes, id)
			}
		}
		// Filtered results must not offer creation based on a partial count.
		page := memoryListPage(scope, mode, store)
		page.Text = "Matching notes in " + scope
		page.Actions = slices.DeleteFunc(page.Actions, func(a Action) bool { return a.Op == "create" })
		if len(page.Actions) == 0 {
			page.Text += "\nNo matching notes."
		}
		page.Actions = append(page.Actions, Action{Op: "list", Key: scope, Label: "All notes"})
		return page, nil
	}
	if req.Op == "list" {
		return memoryListPage(scope, mode, store), nil
	}

	id := key[1]
	if req.Op == "create" {
		if store.Revision != key[1] {
			return Page{}, memoryStale
		}
		if len(store.Notes) >= memoryMaxNotes {
			return Page{}, errors.New("memory scope is full; delete a note before creating another")
		}
		id = home.Token(16)
		if _, exists := store.Notes[id]; exists {
			return Page{}, memoryStale
		}
	}
	note, exists := store.Notes[id]
	if req.Op != "create" && (!exists || (parts == 3 && note.Revision != key[2])) {
		return Page{}, memoryStale
	}
	switch req.Op {
	case "read":
		return memoryNotePage(scope, mode, id, note), nil
	case "draft":
		return Page{
			Text:    "Memory / " + scope + "\n\nNote ready to insert into your draft. Nothing has been added or sent.\n\n" + note.Text,
			Context: note.Text,
		}, nil
	case "delete":
		delete(store.Notes, id)
	case "create", "replace":
		text := strings.ReplaceAll(req.Input, "\r\n", "\n")
		if !validMemoryText(text) {
			return Page{}, memoryBadText
		}
		note = memoryNote{Revision: home.Token(16), Text: text}
		store.Notes[id] = note
	}
	store.Revision = home.Token(16)
	data, err := json.Marshal(store)
	if err != nil {
		return Page{}, memoryStorage
	}
	if len(data) > memoryMaxStore {
		return Page{}, errors.New("memory scope is full; shorten or delete notes before saving")
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	if err := home.Atomic(host.Root, file, data); err != nil {
		return Page{}, memoryStorage
	}
	if req.Op == "delete" {
		return memoryListPage(scope, mode, store), nil
	}
	return memoryNotePage(scope, mode, id, note), nil
}

func memoryScopes(root *os.Root) (map[string]string, error) {
	data, err := home.ReadPrivateConfig(root, memoryConfig)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var scopes map[string]string
	if err != nil || json.Unmarshal(data, &scopes) != nil || scopes == nil || len(scopes) > memoryMaxScopes {
		return nil, invalidMemoryConfig()
	}
	for id, mode := range scopes {
		if !memoryScopeID.MatchString(id) || (mode != "read" && mode != "write") {
			return nil, invalidMemoryConfig()
		}
	}
	return scopes, nil
}

func invalidMemoryConfig() error {
	return errors.New(`memory-scopes.json must be a private JSON object with up to 64 lowercase scope IDs mapped to "read" or "write" (example: {"personal":"write","reference":"read"})`)
}

func loadMemory(root *os.Root, file string) (memoryStore, error) {
	data, err := home.ReadPrivateConfig(root, file)
	if errors.Is(err, fs.ErrNotExist) {
		return memoryStore{Revision: memoryInitial, Notes: make(map[string]memoryNote)}, nil
	}
	var store memoryStore
	if err != nil || json.Unmarshal(data, &store, json.RejectUnknownMembers(true)) != nil || !memoryToken.MatchString(store.Revision) || store.Notes == nil || len(store.Notes) > memoryMaxNotes {
		return memoryStore{}, memoryStorage
	}
	for id, note := range store.Notes {
		if !memoryToken.MatchString(id) || !memoryToken.MatchString(note.Revision) || !validMemoryText(note.Text) {
			return memoryStore{}, memoryStorage
		}
	}
	return store, nil
}

func validMemoryText(text string) bool {
	if len(text) > memoryMaxText || !utf8.ValidString(text) || strings.TrimSpace(text) == "" {
		return false
	}
	for _, r := range text {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return false
		}
	}
	return true
}

func memoryScopePage(scopes map[string]string) Page {
	if len(scopes) == 0 {
		return Page{Text: `No memory scopes configured. Create a private file named memory-scopes.json (chmod 600) in TukTuk home with, for example:

{"personal":"write","reference":"read"}

Use "write" to create and manage notes or "read" for existing notes only.`}
	}
	page := Page{Text: "Choose a memory scope. Notes are never added to your chat automatically.", Actions: make([]Action, 0, len(scopes))}
	for id, mode := range scopes {
		page.Actions = append(page.Actions, Action{Label: id + " (" + mode + ")", Op: "list", Key: id})
	}
	slices.SortFunc(page.Actions, func(a, b Action) int { return strings.Compare(a.Key, b.Key) })
	return page
}

func memoryListPage(scope, mode string, store memoryStore) Page {
	page := Page{Text: "Memory / " + scope + " (" + mode + ")", Actions: make([]Action, 0, len(store.Notes)+1)}
	for id, note := range store.Notes {
		page.Actions = append(page.Actions, Action{Label: memoryTitle(note.Text), Op: "read", Key: scope + ":" + id})
	}
	slices.SortFunc(page.Actions, func(a, b Action) int {
		if byLabel := strings.Compare(a.Label, b.Label); byLabel != 0 {
			return byLabel
		}
		return strings.Compare(a.Key, b.Key)
	})
	if len(store.Notes) == 0 {
		page.Text += "\n\nNo notes in this scope."
		if mode == "read" {
			page.Text += " To add notes, the home operator must grant this scope write access."
		}
	}
	if mode == "write" && len(store.Notes) < memoryMaxNotes {
		page.Actions = append(page.Actions, Action{
			Label:   "Create note",
			Op:      "create",
			Key:     scope + ":" + store.Revision,
			Prompt:  "Note text (first line is the title; up to 16 KiB)",
			Confirm: "Save this private note in " + scope + "?",
		})
	}
	if len(store.Notes) > 0 {
		page.Actions = append(page.Actions, Action{Label: "Search notes", Op: "search", Key: scope, Prompt: "Title or body contains"})
	}
	return page
}

func memoryNotePage(scope, mode, id string, note memoryNote) Page {
	key := scope + ":" + id + ":" + note.Revision
	page := Page{
		Text:    "Memory / " + scope + "\n\n" + note.Text,
		Actions: []Action{{Label: "Prepare note for draft", Op: "draft", Key: key}},
	}
	if mode == "write" {
		page.Actions = append(page.Actions,
			Action{Label: "Replace note", Op: "replace", Key: key, Prompt: "Replacement note (first line is the title; up to 16 KiB)", Confirm: "Replace the entire note in " + scope + "?"},
			Action{Label: "Delete note", Op: "delete", Key: key, Confirm: "Permanently delete this note from " + scope + "?"},
		)
	}
	return page
}

func memoryTitle(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.TrimSpace(line)
	const limit = 160
	if end := limit; len(line) > end {
		for !utf8.RuneStart(line[end]) {
			end--
		}
		line = line[:end] + "…"
	}
	return strings.ReplaceAll(line, "\t", " ")
}
