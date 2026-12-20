package builtin

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"tuktuk/internal/home"
)

const (
	instructionsMaxPackages = 24
	instructionsMaxVersions = 8
	instructionsMaxText     = 4 << 10
	instructionsMaxContext  = 12 << 10
)

var (
	instructionsID          = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	instructionsTarget      = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,128}$`)
	instructionsStateToken  = regexp.MustCompile(`^[a-f0-9]{32}$`)
	instructionsFingerprint = regexp.MustCompile(`^[a-f0-9]{64}$`)
	instructionsStale       = errors.New("instruction library changed; reopen the library and review again")
	instructionsBadState    = errors.New("cannot read or save private instruction library state")
	instructionsReviewKey   = sync.OnceValue(func() []byte { return []byte(home.Token(32)) })
	instructionsMu          sync.Mutex
)

type instructionsCatalog struct {
	Version  int                            `json:"version"`
	Packages map[string]instructionsPackage `json:"packages"`
}

type instructionsPackage struct {
	Source   string                `json:"source"`
	Versions []instructionsVersion `json:"versions"` // newest first
}

type instructionsVersion struct {
	Version  string `json:"version"`
	Kind     string `json:"kind"`
	Scope    string `json:"scope"`
	Match    string `json:"match,omitempty"`
	Slot     string `json:"slot,omitempty"`
	Priority int    `json:"priority,omitempty"`
	Hook     string `json:"hook,omitempty"`
	Text     string `json:"text"`
}

type instructionsRef struct {
	Version     string `json:"version"`
	Fingerprint string `json:"fingerprint"`
}

type instructionsInstall struct {
	Current  instructionsRef  `json:"current"`
	Previous *instructionsRef `json:"previous,omitempty"`
	Active   bool             `json:"active"`
}

type instructionsState struct {
	Version   int                            `json:"version"`
	Revision  string                         `json:"revision"`
	Installed map[string]instructionsInstall `json:"installed"`
}

type instructionsLibrary struct {
	module   instructionsModule
	catalog  instructionsCatalog
	state    instructionsState
	snapshot string
}

type instructionsModule struct {
	title, catalogFile, stateFile, example, help, previewPrompt string
	skills                                                      bool
}

func (m instructionsModule) setup() string {
	return m.title + "\n\nDiscovery is local and read-only. Under $TUKTUK_HOME, create " + m.catalogFile + ` (owner-only 0600 or 0400, up to 64 KiB). Example:
` + m.example + `

List up to 24 package IDs and up to 8 versions each, newest first. IDs use lowercase letters, digits, underscores and hyphens. Text is limited to 4 KiB per version. Use scope "global" or a project ID. Optional match is a case-sensitive relative path glob (* does not cross /). The target is just a label; no files are read.

Inspect, install an exact version, then activate it. New installs, changes and rollbacks are inactive until approved. Removing a package or version blocks its use while absent; deactivate or remove its installation to withdraw approval permanently. Text already returned to your client or copied into your draft cannot be withdrawn.

` + m.help + `

Review the preview, prepare it, then use Add to draft. Nothing is applied on open, install, activation or send.`
}

func (m instructionsModule) open(ctx context.Context, host Host, req Request) (Page, error) {
	switch req.Op {
	case "open", "search", "preview":
		if req.Key != "" {
			return Page{}, ErrInvalid
		}
	case "inspect", "version", "install", "activate", "deactivate", "rollback", "remove", "prepare":
		if req.Key == "" {
			return Page{}, ErrInvalid
		}
	default:
		return Page{}, ErrInvalid
	}
	if len(req.Key) > 384 || len(req.Input) > 200 || (req.Input != "" && req.Op != "search" && req.Op != "preview") {
		return Page{}, ErrInvalid
	}

	instructionsMu.Lock()
	defer instructionsMu.Unlock()
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	lib, err := m.load(host.Root)
	if err != nil {
		if req.Op == "open" {
			return Page{Text: m.setup() + "\n\nUnavailable: " + err.Error()}, nil
		}
		return Page{}, err
	}
	switch req.Op {
	case "open":
		return lib.homePage(""), nil
	case "search":
		query := strings.ToLower(strings.TrimSpace(req.Input))
		if !instructionsID.MatchString(query) {
			return Page{}, errors.New("enter a package or source ID (or part of one)")
		}
		return lib.homePage(query), nil
	case "preview":
		args := strings.Fields(req.Input)
		if m.skills {
			if len(args) < 2 || len(args) > 3 {
				return Page{}, errors.New("enter an active skill ID, project ID, and optional target")
			}
			if len(args) == 2 {
				args = append(args, "")
			}
			return lib.contextPage(args[1], args[2], args[0], false)
		}
		if len(args) == 0 || len(args) > 2 {
			return Page{}, errors.New("enter a project ID and optional target")
		}
		if len(args) == 1 {
			args = append(args, "")
		}
		return lib.contextPage(args[0], args[1], "", false)
	case "inspect":
		if !instructionsID.MatchString(req.Key) {
			return Page{}, ErrInvalid
		}
		return lib.packagePage(req.Key)
	case "version":
		id, version, ok := strings.Cut(req.Key, ":")
		if !ok || !instructionsID.MatchString(id) || !instructionsID.MatchString(version) {
			return Page{}, ErrInvalid
		}
		return lib.versionPage(id, version)
	}

	signature, payload, signed := strings.Cut(req.Key, ":")
	snapshot, key, ok := strings.Cut(payload, ":")
	if !signed || !ok || !hmac.Equal([]byte(signature), []byte(m.reviewSignature(req.Op, payload))) {
		return Page{}, ErrInvalid
	}
	if snapshot != lib.snapshot {
		return Page{}, instructionsStale
	}
	if req.Op == "prepare" {
		args := strings.Split(key, ":")
		if len(args) != 3 {
			return Page{}, ErrInvalid
		}
		return lib.contextPage(args[0], args[1], args[2], true)
	}
	id, version, hasVersion := strings.Cut(key, ":")
	if !instructionsID.MatchString(id) || (req.Op == "install") != hasVersion || (hasVersion && !instructionsID.MatchString(version)) {
		return Page{}, ErrInvalid
	}
	if err := lib.change(ctx, host.Root, req.Op, id, version); err != nil {
		return Page{}, err
	}
	if req.Op == "remove" {
		return lib.homePage(""), nil
	}
	return lib.packagePage(id)
}

// Bind a review to the displayed operation, destination and library snapshot.
// A restart expires open reviews; no secret or pending request is persisted.
func (m instructionsModule) reviewSignature(op, payload string) string {
	mac := hmac.New(sha256.New, instructionsReviewKey())
	mac.Write([]byte(m.catalogFile + ":" + op + ":" + payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func (l *instructionsLibrary) reviewKey(op, key string) string {
	payload := l.snapshot + ":" + key
	return l.module.reviewSignature(op, payload) + ":" + payload
}

func (m instructionsModule) load(root *os.Root) (instructionsLibrary, error) {
	lib := instructionsLibrary{module: m}
	data, err := home.ReadPrivateConfig(root, m.catalogFile)
	if !errors.Is(err, fs.ErrNotExist) {
		if err != nil || json.Unmarshal(data, &lib.catalog, json.RejectUnknownMembers(true)) != nil || !lib.catalog.valid(m.skills) {
			return lib, fmt.Errorf("%s must be a private version-1 catalog of bounded declarative packages", m.catalogFile)
		}
	}
	catalogHash := sha256.Sum256(data)
	data, err = home.ReadPrivateConfig(root, m.stateFile)
	if errors.Is(err, fs.ErrNotExist) {
		lib.state = instructionsState{Version: 1, Revision: "empty", Installed: make(map[string]instructionsInstall)}
	} else if err != nil || json.Unmarshal(data, &lib.state, json.RejectUnknownMembers(true)) != nil || !lib.state.valid() {
		return lib, instructionsBadState
	}
	lib.setSnapshot(catalogHash)
	return lib, nil
}

func (l *instructionsLibrary) setSnapshot(catalogHash [sha256.Size]byte) {
	l.snapshot = hex.EncodeToString(catalogHash[:]) + "." + l.state.Revision
}

func (c instructionsCatalog) valid(skills bool) bool {
	if c.Version != 1 || c.Packages == nil || len(c.Packages) > instructionsMaxPackages {
		return false
	}
	for id, pkg := range c.Packages {
		if !instructionsID.MatchString(id) || !instructionsID.MatchString(pkg.Source) || len(pkg.Versions) == 0 || len(pkg.Versions) > instructionsMaxVersions {
			return false
		}
		seen := make(map[string]bool, len(pkg.Versions))
		for _, v := range pkg.Versions {
			if (v.Kind == "skill") != skills || !v.valid() || seen[v.Version] {
				return false
			}
			seen[v.Version] = true
		}
	}
	return true
}

func (v instructionsVersion) valid() bool {
	if !instructionsID.MatchString(v.Version) || !instructionsID.MatchString(v.Scope) || len(v.Text) > instructionsMaxText || strings.TrimSpace(v.Text) == "" || !utf8.ValidString(v.Text) || v.Priority < -100 || v.Priority > 100 {
		return false
	}
	for _, r := range v.Text {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return false
		}
	}
	if v.Match != "" {
		if len(v.Match) > 128 || !fs.ValidPath(v.Match) || strings.ContainsAny(v.Match, "\\\r\n\t") {
			return false
		}
		for _, r := range v.Match {
			if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._/-*?[]^", r) {
				return false
			}
		}
		if _, err := path.Match(v.Match, ""); err != nil {
			return false
		}
	}
	switch v.Kind {
	case "skill":
		return v.Slot == "" && v.Hook == "" && v.Priority == 0
	case "rule":
		return instructionsID.MatchString(v.Slot) && v.Hook == ""
	case "hook":
		return v.Slot == "" && (v.Hook == "prepend" || v.Hook == "append")
	}
	return false
}

func (s instructionsState) valid() bool {
	if s.Version != 1 || !instructionsStateToken.MatchString(s.Revision) || s.Installed == nil || len(s.Installed) > instructionsMaxPackages {
		return false
	}
	for id, item := range s.Installed {
		if !instructionsID.MatchString(id) || !item.Current.valid() || (item.Previous != nil && (!item.Previous.valid() || *item.Previous == item.Current)) {
			return false
		}
	}
	return true
}

func (r instructionsRef) valid() bool {
	return instructionsID.MatchString(r.Version) && instructionsFingerprint.MatchString(r.Fingerprint)
}

func (p instructionsPackage) version(id string) (instructionsVersion, bool) {
	for _, v := range p.Versions {
		if v.Version == id {
			return v, true
		}
	}
	return instructionsVersion{}, false
}

func (p instructionsPackage) ref(v instructionsVersion) instructionsRef {
	// All fields are validated strings or integers. The source is part of the pin
	// so moving a version to another source cannot inherit approval.
	data, _ := json.Marshal(v)
	data = append(data, p.Source...)
	sum := sha256.Sum256(data)
	return instructionsRef{Version: v.Version, Fingerprint: hex.EncodeToString(sum[:])}
}

func (p instructionsPackage) pinned(ref instructionsRef) (instructionsVersion, bool) {
	v, ok := p.version(ref.Version)
	return v, ok && p.ref(v) == ref
}

func (l *instructionsLibrary) change(ctx context.Context, root *os.Root, op, id, version string) error {
	pkg := l.catalog.Packages[id]
	item, installed := l.state.Installed[id]
	if op != "install" && !installed {
		return instructionsStale
	}
	switch op {
	case "install":
		v, ok := pkg.version(version)
		if !ok {
			return instructionsStale
		}
		next := pkg.ref(v)
		if item.Current == next {
			return instructionsStale
		}
		if installed {
			previous := item.Current
			item.Previous = &previous
		} else if len(l.state.Installed) == instructionsMaxPackages {
			return errors.New("instruction library is full; remove an installation before adding another")
		}
		item.Current, item.Active = next, false
	case "activate":
		if _, ok := pkg.pinned(item.Current); !ok || item.Active {
			return instructionsStale
		}
		item.Active = true
	case "deactivate":
		if !item.Active {
			return instructionsStale
		}
		item.Active = false
	case "rollback":
		if item.Previous == nil {
			return instructionsStale
		}
		if _, ok := pkg.pinned(*item.Previous); !ok {
			return instructionsStale
		}
		previous := item.Current
		item.Current, item.Previous, item.Active = *item.Previous, &previous, false
	}
	if op == "remove" {
		delete(l.state.Installed, id)
	} else {
		l.state.Installed[id] = item
	}
	l.state.Revision = home.Token(16)
	data, err := json.Marshal(l.state)
	if err != nil {
		return instructionsBadState
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if home.Atomic(root, l.module.stateFile, data) != nil {
		return instructionsBadState
	}
	catalogHash, _, _ := strings.Cut(l.snapshot, ".")
	l.snapshot = catalogHash + "." + l.state.Revision
	return nil
}

func (l *instructionsLibrary) homePage(query string) Page {
	page := Page{Actions: []Action{
		{Label: "Search packages", Op: "search", Prompt: "Package or source ID (or part of one)"},
		{Label: "Preview draft context", Op: "preview", Prompt: l.module.previewPrompt},
	}}
	if query != "" {
		page.Text = l.module.title + " / Search: " + query
		page.Actions = append(page.Actions, Action{Label: "Show all packages and setup", Op: "open"})
	} else {
		page.Text = l.module.setup()
	}
	var ids []string
	for id, pkg := range l.catalog.Packages {
		if strings.Contains(id, query) || strings.Contains(pkg.Source, query) {
			ids = append(ids, id)
		}
	}
	for id := range l.state.Installed {
		if _, listed := l.catalog.Packages[id]; !listed && strings.Contains(id, query) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		page.Text += "\n\nNo matching packages."
	}
	slices.Sort(ids)
	for _, id := range ids {
		state := "available"
		if item, ok := l.state.Installed[id]; ok {
			if _, approved := l.catalog.Packages[id].pinned(item.Current); !approved {
				state = "source changed or revoked"
			} else if item.Active {
				state = "active " + item.Current.Version
			} else {
				state = "installed " + item.Current.Version + ", inactive"
			}
		}
		page.Actions = append(page.Actions, Action{Label: id + " — " + state, Op: "inspect", Key: id})
	}
	return page
}

func (l *instructionsLibrary) packagePage(id string) (Page, error) {
	pkg, listed := l.catalog.Packages[id]
	item, installed := l.state.Installed[id]
	if !listed && !installed {
		return Page{}, ErrInvalid
	}
	page := Page{Text: l.module.title + " / " + id, Actions: []Action{{Label: "Back to library", Op: "open"}}}
	if listed {
		page.Text += "\nSource: " + pkg.Source
		for i, v := range pkg.Versions {
			label := "Inspect " + v.Version + " (" + v.Kind + ")"
			if i == 0 {
				label += " — latest"
			}
			page.Actions = append(page.Actions, Action{Label: label, Op: "version", Key: id + ":" + v.Version})
		}
	}
	if !installed {
		page.Text += "\nNot installed. Inspect a version before installing."
		return page, nil
	}
	page.Text += "\nPinned: " + item.Current.Version
	if _, approved := pkg.pinned(item.Current); !approved {
		page.Text += "\nThe pinned source was changed or revoked. It cannot contribute context."
	} else if item.Active {
		page.Text += " (active)"
	} else {
		page.Text += " (inactive). Inspect the pinned version to activate it."
	}
	if item.Active {
		page.Actions = append(page.Actions, Action{Label: "Deactivate", Op: "deactivate", Key: l.reviewKey("deactivate", id), Confirm: "Stop using this installed version in new context previews?"})
	}
	if item.Previous != nil {
		if _, approved := pkg.pinned(*item.Previous); approved {
			page.Actions = append(page.Actions, Action{Label: "Roll back to " + item.Previous.Version, Op: "rollback", Key: l.reviewKey("rollback", id), Confirm: "Restore the previously installed version, keeping it inactive?"})
		} else {
			page.Text += "\nThe previous pin is no longer approved by the catalog."
		}
	}
	page.Actions = append(page.Actions, Action{Label: "Remove installation", Op: "remove", Key: l.reviewKey("remove", id), Confirm: "Remove this installation and its rollback pin? Its catalog entry will remain available."})
	return page, nil
}

func (l *instructionsLibrary) versionPage(id, version string) (Page, error) {
	pkg := l.catalog.Packages[id]
	v, ok := pkg.version(version)
	if !ok {
		return Page{}, instructionsStale
	}
	page := Page{
		Text:    fmt.Sprintf("%s / %s@%s\nSource: %s\nKind: %s\nScope: %s", l.module.title, id, version, pkg.Source, v.Kind, v.Scope),
		Actions: []Action{{Label: "Back to package", Op: "inspect", Key: id}},
	}
	if v.Match != "" {
		page.Text += "\nTarget matches: " + v.Match
	}
	if v.Kind == "rule" {
		page.Text += fmt.Sprintf("\nSlot: %s\nPriority: %d", v.Slot, v.Priority)
	} else if v.Kind == "hook" {
		page.Text += fmt.Sprintf("\nOn explicit draft preview: %s\nPriority: %d", v.Hook, v.Priority)
	}
	page.Text += "\n\n" + v.Text
	item, installed := l.state.Installed[id]
	if item.Current != pkg.ref(v) {
		label := "Install and pin " + version
		if installed {
			label = "Replace pin with " + version
		}
		page.Actions = append(page.Actions, Action{Label: label, Op: "install", Key: l.reviewKey("install", id+":"+version), Confirm: "Install exactly the displayed version? It will remain inactive until approved."})
	} else if !item.Active {
		page.Actions = append(page.Actions, Action{Label: "Activate " + version, Op: "activate", Key: l.reviewKey("activate", id), Confirm: "Allow the displayed text to be included in explicitly requested matching context previews?"})
	}
	return page, nil
}

type instructionsContribution struct {
	id, source string
	instructionsVersion
}

func instructionsOrder(a, b instructionsContribution) int {
	if (a.Scope == "global") != (b.Scope == "global") {
		if a.Scope == "global" {
			return 1
		}
		return -1
	}
	return b.Priority - a.Priority
}

func instructionsMatches(v instructionsVersion, scope, target string) bool {
	if v.Scope != "global" && v.Scope != scope {
		return false
	}
	if v.Match == "" {
		return true
	}
	match, _ := path.Match(v.Match, target)
	return target != "" && match
}

func (c instructionsContribution) origin() string {
	return c.id + "@" + c.Version + " (" + c.source + ", " + c.Scope + ")"
}

func (l *instructionsLibrary) contextPage(scope, target, skill string, prepare bool) (Page, error) {
	if !instructionsID.MatchString(scope) || (skill != "") != l.module.skills || (l.module.skills && !instructionsID.MatchString(skill)) {
		return Page{}, ErrInvalid
	}
	if target == "-" {
		target = ""
	}
	if target != "" && (target == "." || !instructionsTarget.MatchString(target) || !fs.ValidPath(target)) {
		return Page{}, errors.New("target must be a relative path with no traversal (or - for no target)")
	}
	var rules, prefix, suffix []instructionsContribution
	var selected instructionsContribution
	var unavailable []string
	for id, item := range l.state.Installed {
		if !item.Active || (l.module.skills && skill != id) {
			continue
		}
		pkg := l.catalog.Packages[id]
		v, approved := pkg.pinned(item.Current)
		if !approved {
			unavailable = append(unavailable, id)
			continue
		}
		if !instructionsMatches(v, scope, target) {
			continue
		}
		c := instructionsContribution{id: id, source: pkg.Source, instructionsVersion: v}
		switch v.Kind {
		case "skill":
			if skill == id {
				selected = c
			}
		case "rule":
			rules = append(rules, c)
		case "hook":
			if v.Hook == "prepend" {
				prefix = append(prefix, c)
			} else {
				suffix = append(suffix, c)
			}
		}
	}
	if skill != "" && selected.id == "" {
		return Page{}, errors.New("selected skill is not active, no longer approved, or does not match this scope and target")
	}
	page := Page{Text: l.module.title + " / Draft context for " + scope, Actions: []Action{{Label: "Back to library", Op: "open"}}}
	if target != "" {
		page.Text += " / " + target
	}
	if len(unavailable) != 0 {
		slices.Sort(unavailable)
		page.Text += "\nOmitted changed or revoked pins: " + strings.Join(unavailable, ", ")
	}
	order := func(a, b instructionsContribution) int {
		if n := instructionsOrder(a, b); n != 0 {
			return n
		}
		return strings.Compare(a.id, b.id)
	}
	slices.SortFunc(rules, func(a, b instructionsContribution) int {
		if n := strings.Compare(a.Slot, b.Slot); n != 0 {
			return n
		}
		return order(a, b)
	})
	slices.SortFunc(prefix, order)
	slices.SortFunc(suffix, order)
	var body strings.Builder
	var oversized bool
	appendContribution := func(c instructionsContribution) {
		header := "[" + c.Kind + " " + c.origin() + "]\n"
		separator := "\n\n"
		if body.Len() == 0 {
			separator = ""
		}
		if oversized || body.Len()+len(separator)+len(header)+len(c.Text) > instructionsMaxContext {
			oversized = true
			return
		}
		body.WriteString(separator)
		body.WriteString(header)
		body.WriteString(c.Text)
	}
	for _, c := range prefix {
		appendContribution(c)
	}
	conflict := false
	for i := 0; i < len(rules); {
		winner := rules[i]
		j := i + 1
		for j < len(rules) && rules[j].Slot == winner.Slot {
			other := rules[j]
			if instructionsOrder(winner, other) == 0 {
				conflict = true
				page.Text += "\nConflict in " + winner.Slot + ": " + winner.origin() + " and " + other.origin()
			} else {
				page.Text += "\nOverridden in " + winner.Slot + ": " + other.origin() + " by " + winner.origin()
			}
			j++
		}
		appendContribution(winner)
		i = j
	}
	if selected.id != "" {
		appendContribution(selected)
	}
	for _, c := range suffix {
		appendContribution(c)
	}
	switch {
	case conflict:
		page.Text += "\n\nResolve rule conflicts before preparing context. No text is ready to add."
	case oversized:
		page.Text += "\n\nMatching text exceeds 12 KiB. Narrow the selection or deactivate a contribution; nothing was truncated or prepared."
	case body.Len() == 0:
		page.Text += "\n\nNo active contributions match."
	case prepare:
		page.Context = body.String()
		page.Text += "\n\nReady to add to your draft. Nothing has been added or sent.\n\n" + page.Context
	default:
		page.Text += "\n\nReview this text before preparing it. Nothing has been added or sent.\n\n" + body.String()
		page.Actions = append(page.Actions, Action{Label: "Prepare displayed context", Op: "prepare", Key: l.reviewKey("prepare", scope+":"+target+":"+skill)})
	}
	return page, nil
}
