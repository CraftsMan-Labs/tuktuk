package builtin

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"tuktuk/internal/home"
)

const (
	forgeConfig   = "omt-forge.json"
	forgePageSize = 20
	forgeMaxPage  = 50
	forgeWireMax  = 2 << 20
	forgeBodyMax  = 8 << 10
)

var forgePlugin = Plugin{
	ID: "omt-forge", Title: "Forge · GitHub and GitLab", Permission: "network:forge",
	Description: "Read issues and pull or merge requests in owner-allowlisted repositories. Publish only explicitly enabled and reviewed mutations.",
	Open:        openForge,
	SetEnabled:  setForgeEnabled,
}

const forgeHelp = `Forge — GitHub and GitLab

Choose an owner-approved repository. Opening this page or a repository menu does not contact a forge. Listing, inspecting, and preparing a review can send authenticated reads. Nothing is added to the chat draft.

The TukTuk owner can configure omt-forge.json at the TukTuk home root (0600 or 0400):

{
  "repositories": {
    "example": {"provider":"github", "repository":"owner/repo"},
    "team": {"provider":"gitlab", "repository":"group/subgroup/project",
             "account":"TukTuk bot", "token":"REPLACE_WITH_PRIVATE_TOKEN",
             "mutations":["issue-create", "issue-comment", "change-comment"]}
  }
}

Without a token, reads are anonymous and writes are disabled. Use a repository-scoped token with the minimum permissions; account is the label shown in reviews. Optional api overrides the provider default (https://api.github.com or https://gitlab.com/api/v4) for self-managed servers, e.g. https://github.example/api/v3. Use HTTPS except for loopback IPs. Requests do not follow redirects or use a proxy.

The owner can allow issue-create, issue-comment, issue-close, issue-reopen, change-create, change-comment, change-close, change-reopen, change-approve, or change-merge individually. A change is a GitHub pull request or GitLab merge request. Open one from source and target branches in the same repository; approve or merge an existing change from its changed-files page. Previews may be truncated; inspect the complete change on the forge before deciding. TukTuk rechecks the item before writing. Only the forge can enforce atomic preconditions on the remote write; merge and approval requests also specify the reviewed head commit.

Recent decisions lets either client reopen a pending review or read its outcome without resending it. Reviews and outcomes expire after five minutes and are forgotten when this plugin is disabled or TukTuk restarts. If a write's outcome is uncertain, check the remote state before preparing another.`

type forgeRepo struct {
	Provider   string   `json:"provider"`
	Repository string   `json:"repository"`
	API        string   `json:"api,omitempty"`
	Account    string   `json:"account,omitempty"`
	Token      string   `json:"token,omitempty"`
	Mutations  []string `json:"mutations,omitempty"`
}

var (
	forgeAlias    = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,32}$`)
	forgeSegment  = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,99}$`)
	forgeGitHubRepo = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,100}$`)
	forgeSHA      = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	forgeChanged  = errors.New("Forge configuration, selection, or permission changed. Reopen Forge and select the repository again.")
	forgeMutation = []string{"issue-create", "issue-comment", "issue-close", "issue-reopen", "change-create", "change-comment", "change-close", "change-reopen", "change-approve", "change-merge"}
	forgeHomes    = struct {
		sync.Mutex
		active map[*os.Root]*forgeHome
	}{active: make(map[*os.Root]*forgeHome)}
)

func loadForge(root *os.Root) (map[string]forgeRepo, error) {
	data, err := home.ReadPrivateConfig(root, forgeConfig)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("Cannot read private omt-forge.json. Use an owner-only regular file (0600 or 0400, up to 64 KiB).")
	}
	var config struct {
		Repositories map[string]forgeRepo `json:"repositories"`
	}
	if json.Unmarshal(data, &config, json.RejectUnknownMembers(true)) != nil || config.Repositories == nil || len(config.Repositories) > 32 {
		return nil, errors.New("Invalid omt-forge.json: expected a repositories object with up to 32 named entries.")
	}
	for alias, repo := range config.Repositories {
		if !forgeAlias.MatchString(alias) {
			return nil, errors.New("Invalid forge repository alias: use 1–32 letters, digits, hyphens or underscores.")
		}
		if !repo.valid() {
			return nil, errors.New("Invalid forge repository settings. Check the provider, repository path, API, account, token, and mutation names.")
		}
		config.Repositories[alias] = repo
	}
	for alias, repo := range config.Repositories {
		for _, secret := range config.Repositories {
			if secret.Token != "" && (strings.Contains(alias, secret.Token) || strings.Contains(repo.Repository, secret.Token) ||
				strings.Contains(repo.API, secret.Token) || strings.Contains(repo.Account, secret.Token)) {
				return nil, errors.New("A forge token also appears in a repository alias, path, API, or account field.")
			}
		}
	}
	return config.Repositories, nil
}

func (r *forgeRepo) valid() bool {
	if len(r.Repository) > 512 {
		return false
	}
	segments := strings.Split(r.Repository, "/")
	switch r.Provider {
	case "github":
		if r.API == "" {
			r.API = "https://api.github.com"
		}
		if len(segments) != 2 {
			return false
		}
	case "gitlab":
		if r.API == "" {
			r.API = "https://gitlab.com/api/v4"
		}
		if len(segments) < 2 || len(segments) > 10 {
			return false
		}
	default:
		return false
	}
	for i, segment := range segments {
		valid := forgeSegment.MatchString(segment)
		if r.Provider == "github" && i == 1 {
			valid = forgeGitHubRepo.MatchString(segment) && segment != "." && segment != ".."
		}
		if !valid || strings.HasSuffix(segment, ".git") {
			return false
		}
	}
	r.API = strings.TrimRight(r.API, "/")
	if !mcpEndpointOK(r.API) || strings.ContainsAny(r.API, "?%\\") {
		return false
	}
	u, _ := url.Parse(r.API) // mcpEndpointOK already validated it.
	if u.Path != "" {
		for _, piece := range strings.Split(u.Path[1:], "/") {
			if !forgeSegment.MatchString(piece) {
				return false
			}
		}
	}
	if r.Token == "" {
		return r.Account == "" && len(r.Mutations) == 0
	}
	if len(r.Token) < 8 || len(r.Token) > 1024 || !mcpBearer.MatchString(r.Token) || !forgeInputText(r.Account, 64, false) || len(r.Mutations) > len(forgeMutation) {
		return false
	}
	for i, mutation := range r.Mutations {
		if !slices.Contains(forgeMutation, mutation) || slices.Contains(r.Mutations[:i], mutation) {
			return false
		}
	}
	return true
}

func (r forgeRepo) heading(alias string) string {
	account := "anonymous"
	if r.Token != "" {
		account = r.render(strconv.Quote(r.Account), 256)
	}
	return fmt.Sprintf("Forge: %s · %s · %s\nAPI: %s\nAccount: %s", r.render(alias, 64), r.Provider, r.render(r.Repository, 512), r.render(r.API, 1536), account)
}

func (r forgeRepo) render(text string, max int) string {
	if r.Token != "" {
		text = strings.ReplaceAll(text, r.Token, "[redacted]")
	}
	shown, truncated := mcpSafeText(text, max)
	if truncated {
		shown += "\n[Preview truncated.]"
	}
	return shown
}

func (r forgeRepo) short(text string) string {
	if r.Token != "" {
		text = strings.ReplaceAll(text, r.Token, "[redacted]")
	}
	shown, truncated := mcpSafeText(text, 120)
	if truncated {
		shown += "…"
	}
	return strconv.Quote(shown)
}

// An enable cycle owns its opaque links and pending decisions. Disable cancels
// its outstanding requests and makes even a previously reviewed write unusable.
// A request the forge has already received cannot be undone.
type forgeHome struct {
	ctx     context.Context
	cancel  context.CancelFunc
	seal    string
	mu      sync.Mutex
	reviews map[string]*forgeReview
}

func setForgeEnabled(host Host, enabled bool) {
	forgeHomes.Lock()
	defer forgeHomes.Unlock()
	if previous := forgeHomes.active[host.Root]; previous != nil {
		previous.cancel()
		delete(forgeHomes.active, host.Root)
	}
	if enabled {
		ctx, cancel := context.WithCancel(context.Background())
		forgeHomes.active[host.Root] = &forgeHome{ctx: ctx, cancel: cancel, seal: rand.Text(), reviews: make(map[string]*forgeReview)}
	}
}

type forgeTarget struct {
	alias, kind string
	number      int
	page        int
	revision    string
}

func (s *forgeHome) key(repo forgeRepo, op string, t forgeTarget) string {
	fields := fmt.Sprintf("%s:%s:%d:%d:%s", t.alias, t.kind, t.number, t.page, t.revision)
	mac := hmac.New(sha256.New, []byte(s.seal))
	fmt.Fprintf(mac, "%s\x00%s\x00", op, fields)
	settings, _ := json.Marshal(repo)
	mac.Write(settings)
	return fields + ":" + hex.EncodeToString(mac.Sum(nil))
}

func (s *forgeHome) selectTarget(repos map[string]forgeRepo, op, key string) (forgeRepo, forgeTarget, error) {
	parts := strings.Split(key, ":")
	if len(parts) != 6 {
		return forgeRepo{}, forgeTarget{}, forgeChanged
	}
	repo, ok := repos[parts[0]]
	if !ok {
		return forgeRepo{}, forgeTarget{}, forgeChanged
	}
	number, nErr := strconv.Atoi(parts[2])
	page, pErr := strconv.Atoi(parts[3])
	target := forgeTarget{alias: parts[0], kind: parts[1], number: number, page: page, revision: parts[4]}
	if nErr != nil || pErr != nil || !hmac.Equal([]byte(s.key(repo, op, target)), []byte(key)) {
		return forgeRepo{}, forgeTarget{}, forgeChanged
	}
	return repo, target, nil
}

func (s *forgeHome) action(repo forgeRepo, t forgeTarget, op, label string) Action {
	return Action{Label: label, Op: op, Key: s.key(repo, op, t)}
}

func (s *forgeHome) menu(repo forgeRepo, alias string) Page {
	page := Page{Text: repo.heading(alias) + "\n\nBrowse the repository or find an exact issue or change number. Writes require a separate review."}
	for _, kind := range []string{"issue", "change"} {
		t := forgeTarget{alias: alias, kind: kind, page: 1}
		label := repo.kind(kind)
		page.Actions = append(page.Actions, s.action(repo, t, "list-open", "Open "+label+"s"), s.action(repo, t, "list-all", "All "+label+"s"))
		find := s.action(repo, t, "find", "Find "+label+" by number")
		find.Prompt = "Enter the positive number shown on the repository, without # or !."
		page.Actions = append(page.Actions, find)
		if slices.Contains(repo.Mutations, kind+"-create") {
			page.Actions = append(page.Actions, s.mutationAction(repo, t, kind+"-create", "Create "+label))
		}
	}
	return page
}

func openForge(ctx context.Context, host Host, req Request) (Page, error) {
	mutation, isReview := strings.CutPrefix(req.Op, "review-")
	noKey := req.Op == "open" || req.Op == "decisions"
	if isReview && !slices.Contains(forgeMutation, mutation) ||
		!isReview && req.Op != "find" && req.Input != "" ||
		len(req.Input) > 16<<10 || len(req.Key) > 2048 || noKey != (req.Key == "") {
		return Page{}, ErrInvalid
	}
	forgeHomes.Lock()
	state := forgeHomes.active[host.Root]
	forgeHomes.Unlock()
	if state == nil {
		return Page{}, ErrDisabled
	}
	deadline := time.Now().Add(18 * time.Second)
	if earlier, ok := ctx.Deadline(); ok && earlier.Before(deadline) {
		deadline = earlier
	}
	work, cancel := context.WithDeadline(state.ctx, deadline)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	if ctx.Err() != nil {
		cancel()
	}
	if err := work.Err(); err != nil {
		return Page{}, err
	}
	ctx = work
	repos, err := loadForge(host.Root)
	if err != nil {
		return Page{}, err
	}
	switch req.Op {
	case "apply", "outcome":
		return state.apply(ctx, host.Root, repos, req)
	case "decisions":
		return state.recent(repos), nil
	}
	if req.Op == "open" {
		page := Page{Text: forgeHelp}
		aliases := make([]string, 0, len(repos))
		for alias := range repos {
			aliases = append(aliases, alias)
		}
		slices.Sort(aliases)
		for _, alias := range aliases {
			repo := repos[alias]
			page.Actions = append(page.Actions, state.action(repo, forgeTarget{alias: alias}, "repository", "Open "+repo.render(alias, 64)))
		}
		if len(repos) != 0 {
			page.Actions = append(page.Actions, Action{Label: "Recent decisions", Op: "decisions"})
		}
		return page, nil
	}
	repo, t, err := state.selectTarget(repos, req.Op, req.Key)
	if err != nil {
		return Page{}, err
	}
	if state.ctx.Err() != nil {
		return Page{}, ErrDisabled
	}
	if isReview {
		return state.review(ctx, repos, repo, t, req, mutation)
	}
	switch req.Op {
	case "repository":
		return state.menu(repo, t.alias), nil
	case "find":
		raw := strings.TrimSpace(req.Input)
		n, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || n <= 0 || strconv.FormatInt(n, 10) != raw {
			return Page{}, errors.New("Enter a positive repository issue or change number.")
		}
		t.number = int(n)
		return state.detail(ctx, repo, t)
	case "item":
		return state.detail(ctx, repo, t)
	case "list-open", "list-all", "comments", "inline-comments", "reviews", "files":
		return state.browse(ctx, repo, t, req.Op)
	default:
		return Page{}, ErrInvalid
	}
}

func (r forgeRepo) kind(kind string) string {
	if kind == "issue" {
		return "issue"
	}
	if r.Provider == "gitlab" {
		return "merge request"
	}
	return "pull request"
}

func (r forgeRepo) itemLabel(t forgeTarget) string {
	marker := "#"
	if r.Provider == "gitlab" && t.kind == "change" {
		marker = "!"
	}
	return fmt.Sprintf("%s %s%d", r.kind(t.kind), marker, t.number)
}

func (r forgeRepo) path(t forgeTarget) string {
	var base string
	if r.Provider == "gitlab" {
		base = "/projects/" + url.PathEscape(r.Repository)
	} else {
		base = "/repos/" + r.Repository
	}
	if t.kind == "issue" {
		base += "/issues"
	} else if r.Provider == "gitlab" {
		base += "/merge_requests"
	} else {
		base += "/pulls"
	}
	return base
}

func (r forgeRepo) itemPath(t forgeTarget) string {
	return r.path(t) + "/" + strconv.Itoa(t.number)
}

func (r forgeRepo) commentPath(t forgeTarget) string {
	if r.Provider == "gitlab" {
		return r.itemPath(t) + "/notes"
	}
	t.kind = "issue" // GitHub pull request conversations share the issues API.
	return r.itemPath(t) + "/comments"
}

var forgeHTTP = newForgeHTTP()

func newForgeHTTP() *http.Client {
	protocols := &http.Protocols{}
	protocols.SetHTTP1(true)
	return &http.Client{
		Transport: &http.Transport{
			DialContext:            (&net.Dialer{Timeout: 4 * time.Second}).DialContext,
			TLSHandshakeTimeout:    5 * time.Second,
			MaxResponseHeaderBytes: 32 << 10,
			Protocols:              protocols,
			DisableKeepAlives:      true,
			DisableCompression:     true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Only owner configuration supplies the origin. All paths and queries are
// constructed locally, and writes use fresh connections and no replayable body.
func (r forgeRepo) request(ctx context.Context, method, path string, payload []byte, result any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, r.API+path, bytes.NewReader(payload))
	if err != nil {
		return 0, errors.New("could not prepare forge request")
	}
	req.GetBody = nil
	req.Header.Set("User-Agent", "TukTuk")
	if r.Provider == "github" {
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		if r.Token != "" {
			req.Header.Set("Authorization", "Bearer "+r.Token)
		}
	} else {
		req.Header.Set("Accept", "application/json")
		if r.Token != "" {
			req.Header.Set("PRIVATE-TOKEN", r.Token)
		}
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := forgeHTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, errors.New("forge request timed out or was cancelled")
		}
		return 0, errors.New("forge connection failed; check the API address and TLS certificate")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("forge API returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, forgeWireMax+1))
	if err != nil || len(data) > forgeWireMax {
		return resp.StatusCode, errors.New("forge response could not be read within the 2 MiB limit")
	}
	if json.Unmarshal(data, result) != nil {
		return resp.StatusCode, errors.New("forge API returned invalid JSON")
	}
	return resp.StatusCode, nil
}

type forgeAuthor struct {
	Login    string `json:"login"`
	Username string `json:"username"`
}

func (a forgeAuthor) name() string {
	if a.Login != "" {
		return a.Login
	}
	return a.Username
}

type forgeRef struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
	Repo struct {
		FullName string `json:"full_name"`
	} `json:"repo"`
	Project int64 `json:"-"`
}

type forgeItem struct {
	ID            int64       `json:"id"`
	Number        int         `json:"number"`
	IID           int         `json:"iid"`
	Title         string      `json:"title"`
	Body          string      `json:"body"`
	Description   string      `json:"description"`
	State         string      `json:"state"`
	Updated       string      `json:"updated_at"`
	HTMLURL       string      `json:"html_url"`
	WebURL        string      `json:"web_url"`
	User          forgeAuthor `json:"user"`
	Author        forgeAuthor `json:"author"`
	Pull          *struct{}   `json:"pull_request"`
	Draft         bool        `json:"draft"`
	Merged        bool        `json:"merged"`
	MergedAt      string      `json:"merged_at"`
	Head          forgeRef    `json:"head"`
	Base          forgeRef    `json:"base"`
	SourceBranch  string      `json:"source_branch"`
	TargetBranch  string      `json:"target_branch"`
	SourceProject int64       `json:"source_project_id"`
	TargetProject int64       `json:"target_project_id"`
	SHA           string      `json:"sha"`
	DiffRefs      struct {
		HeadSHA  string `json:"head_sha"`
		StartSHA string `json:"start_sha"`
	} `json:"diff_refs"`
}

func (r forgeRepo) normalize(item *forgeItem) {
	if r.Provider == "gitlab" {
		item.Number, item.Body, item.HTMLURL, item.User = item.IID, item.Description, item.WebURL, item.Author
		item.Head = forgeRef{Ref: item.SourceBranch, SHA: item.DiffRefs.HeadSHA, Project: item.SourceProject}
		if item.SHA != "" {
			item.Head.SHA = item.SHA
		}
		item.Base = forgeRef{Ref: item.TargetBranch, SHA: item.DiffRefs.StartSHA, Project: item.TargetProject}
	}
	if item.State == "opened" {
		item.State = "open"
	}
	if item.Merged || item.MergedAt != "" {
		item.State = "merged"
	}
}

func (r forgeRepo) item(ctx context.Context, t forgeTarget) (forgeItem, error) {
	var item forgeItem
	if _, err := r.request(ctx, http.MethodGet, r.itemPath(t), nil, &item); err != nil {
		return forgeItem{}, err
	}
	r.normalize(&item)
	if item.ID <= 0 || item.Number != t.number || item.State == "" || item.Title == "" || item.Pull != nil {
		return forgeItem{}, errors.New("Forge did not return the selected item. On GitHub, select a pull request through the pull-request menu, not the issue menu.")
	}
	return item, nil
}

func (item forgeItem) revision() string {
	// Bind the exact item metadata, including both branch tips if the provider
	// supplies them. Do not store the description in a pending review.
	b, _ := json.Marshal(item)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (s *forgeHome) detail(ctx context.Context, repo forgeRepo, t forgeTarget) (Page, error) {
	item, err := repo.item(ctx, t)
	if err != nil {
		return Page{}, err
	}
	page := Page{Text: repo.heading(t.alias) + "\n\n" + repo.describe(t, item) + "\n\nDescription:\n" + repo.render(item.Body, 16<<10)}
	t.page, t.revision = 1, ""
	page.Actions = append(page.Actions, s.action(repo, t, "comments", "Read conversation"))
	if t.kind == "change" {
		page.Actions = append(page.Actions, s.action(repo, t, "files", "Inspect changed files"))
		if repo.Provider == "github" {
			page.Actions = append(page.Actions, s.action(repo, t, "inline-comments", "Read inline comments"), s.action(repo, t, "reviews", "Read submitted reviews"))
		}
	}
	for _, mutation := range []string{"comment", "close", "reopen"} {
		s.addMutation(&page, repo, t, item, mutation)
	}
	page.Actions = append(page.Actions, s.action(repo, forgeTarget{alias: t.alias}, "repository", "Repository menu"))
	return page, nil
}

func (r forgeRepo) describe(t forgeTarget, item forgeItem) string {
	text := fmt.Sprintf("%s · %s\nTitle: %s\nAuthor: %s\nUpdated: %s", r.itemLabel(t), r.short(item.State), r.short(item.Title), r.short(item.User.name()), r.short(item.Updated))
	if item.HTMLURL != "" {
		text += "\nUpstream: " + strconv.Quote(r.render(item.HTMLURL, 1024))
	}
	if t.kind == "change" {
		text += fmt.Sprintf("\nSource: %s\nTarget: %s\nDraft: %t", r.describeRef(item.Head), r.describeRef(item.Base), item.Draft)
	}
	return text
}

func (r forgeRepo) describeRef(ref forgeRef) string {
	repository := ref.Repo.FullName
	if ref.Project > 0 {
		repository = "project " + strconv.FormatInt(ref.Project, 10)
	}
	if repository != "" {
		return r.short(repository) + " · " + r.short(ref.Ref) + " (" + r.short(ref.SHA) + ")"
	}
	return r.short(ref.Ref) + " (" + r.short(ref.SHA) + ")"
}

type forgeComment struct {
	User      forgeAuthor `json:"user"`
	Author    forgeAuthor `json:"author"`
	Body      string      `json:"body"`
	State     string      `json:"state"`
	Path      string      `json:"path"`
	Created   string      `json:"created_at"`
	Submitted string      `json:"submitted_at"`
}

type forgeFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
	Status           string `json:"status"`
	Patch            string `json:"patch"`
	OldPath          string `json:"old_path"`
	NewPath          string `json:"new_path"`
	Diff             string `json:"diff"`
	NewFile          bool   `json:"new_file"`
	RenamedFile      bool   `json:"renamed_file"`
	DeletedFile      bool   `json:"deleted_file"`
}

func (s *forgeHome) browse(ctx context.Context, repo forgeRepo, t forgeTarget, op string) (Page, error) {
	page := Page{Text: repo.heading(t.alias)}
	query := fmt.Sprintf("?page=%d&per_page=%d", t.page, forgePageSize)
	var count int
	switch op {
	case "list-open", "list-all":
		state := "all"
		if op == "list-open" {
			state = "open"
			if repo.Provider == "gitlab" {
				state = "opened"
			}
		}
		var items []forgeItem
		if _, err := repo.request(ctx, http.MethodGet, repo.path(t)+query+"&state="+state, nil, &items); err != nil {
			return Page{}, err
		}
		count = len(items)
		page.Text += fmt.Sprintf("\n\n%s %ss — page %d\n", state, repo.kind(t.kind), t.page)
		for _, item := range items[:min(count, forgePageSize)] {
			repo.normalize(&item)
			if item.Number <= 0 || item.Pull != nil {
				continue
			}
			it := forgeTarget{alias: t.alias, kind: t.kind, number: item.Number, page: 1}
			label := repo.itemLabel(it) + " · " + repo.short(item.Title)
			page.Text += "\n" + label + " · " + repo.short(item.State)
			page.Actions = append(page.Actions, s.action(repo, it, "item", label))
		}
		if len(page.Actions) == 0 {
			page.Text += "\nNo matching items on this page."
		}
	default:
		page.Text += fmt.Sprintf("\n\n%s · %s — page %d\n", repo.itemLabel(t), strings.ReplaceAll(op, "-", " "), t.page)
		var text strings.Builder
		if op == "files" {
			item, err := repo.item(ctx, t)
			if err != nil {
				return Page{}, err
			}
			page.Text += repo.describe(t, item) + "\n\nPatch previews may omit changes. Inspect the complete revision upstream before approving or merging.\n"
			path := repo.itemPath(t) + "/files"
			if repo.Provider == "gitlab" {
				path = repo.itemPath(t) + "/diffs"
			}
			var files []forgeFile
			if _, err := repo.request(ctx, http.MethodGet, path+query, nil, &files); err != nil {
				return Page{}, err
			}
			count = len(files)
			for _, file := range files[:min(count, forgePageSize)] {
				filename, old, patch, status := file.Filename, file.PreviousFilename, file.Patch, file.Status
				if repo.Provider == "gitlab" {
					filename, patch, status = file.NewPath, file.Diff, "modified"
					switch {
					case file.RenamedFile:
						old, status = file.OldPath, "renamed"
					case file.NewFile:
						status = "added"
					case file.DeletedFile:
						status = "removed"
					}
				}
				fmt.Fprintf(&text, "\n%s · %s", repo.short(filename), repo.short(status))
				if old != "" {
					fmt.Fprintf(&text, " (was %s)", repo.short(old))
				}
				if patch == "" {
					patch = "[No patch supplied by the forge.]"
				}
				fmt.Fprintf(&text, "\n%s\n", repo.render(patch, 2048))
			}
			// Only offer a decision if the item was stable over the patch
			// fetch and the GitLab diff has caught up to the current head.
			approve := slices.Contains(repo.Mutations, "change-approve") && repo.canMutate(item, "approve")
			merge := slices.Contains(repo.Mutations, "change-merge") && repo.canMutate(item, "merge")
			if approve || merge {
				current, err := repo.item(ctx, t)
				if err != nil {
					return Page{}, err
				}
				if current.revision() == item.revision() {
					s.addMutation(&page, repo, t, item, "approve")
					s.addMutation(&page, repo, t, item, "merge")
				} else {
					page.Text += "\nThe change moved while loading the patch. Reopen changed files before deciding.\n"
				}
			}
		} else {
			path := repo.commentPath(t)
			if op != "comments" {
				path = repo.itemPath(t) + "/comments"
				if op == "reviews" {
					path = repo.itemPath(t) + "/reviews"
				}
			}
			var comments []forgeComment
			if _, err := repo.request(ctx, http.MethodGet, path+query, nil, &comments); err != nil {
				return Page{}, err
			}
			count = len(comments)
			for _, comment := range comments[:min(count, forgePageSize)] {
				author, timestamp := comment.User.name(), comment.Created
				if repo.Provider == "gitlab" {
					author = comment.Author.name()
				}
				if timestamp == "" {
					timestamp = comment.Submitted
				}
				fmt.Fprintf(&text, "\n%s · %s", repo.short(author), repo.short(timestamp))
				if comment.State != "" {
					fmt.Fprintf(&text, " · %s", repo.short(comment.State))
				}
				if comment.Path != "" {
					fmt.Fprintf(&text, " · %s", repo.short(comment.Path))
				}
				fmt.Fprintf(&text, "\n%s\n", repo.render(comment.Body, 2048))
			}
		}
		if count == 0 {
			page.Text += "\nNo entries returned."
		} else {
			page.Text += repo.render(text.String(), 24<<10)
		}
		page.Actions = append(page.Actions, s.action(repo, t, "item", "Back to "+repo.itemLabel(t)))
	}
	if t.page > 1 {
		previous := t
		previous.page--
		page.Actions = append(page.Actions, s.action(repo, previous, op, "Previous page"))
	}
	if count >= forgePageSize && t.page < forgeMaxPage {
		next := t
		next.page++
		page.Actions = append(page.Actions, s.action(repo, next, op, "Next page"))
	} else if count >= forgePageSize {
		page.Text += "\n[Page limit reached. Open the exact item by number or continue upstream.]"
	}
	page.Actions = append(page.Actions, s.action(repo, forgeTarget{alias: t.alias}, "repository", "Repository menu"))
	return page, nil
}

func (s *forgeHome) addMutation(page *Page, repo forgeRepo, t forgeTarget, item forgeItem, verb string) {
	mutation := t.kind + "-" + verb
	if slices.Contains(repo.Mutations, mutation) && repo.canMutate(item, verb) {
		t.revision = item.revision()
		page.Actions = append(page.Actions, s.mutationAction(repo, t, mutation, "Review "+verb+" for "+repo.itemLabel(t)))
	}
}

func (r forgeRepo) canMutate(item forgeItem, verb string) bool {
	if item.Updated == "" {
		return false
	}
	switch verb {
	case "comment":
		return true
	case "close":
		return item.State == "open"
	case "reopen":
		return item.State == "closed"
	case "approve", "merge":
		return item.State == "open" && forgeSHA.MatchString(item.Head.SHA) &&
			(r.Provider != "gitlab" || item.Head.SHA == item.DiffRefs.HeadSHA) && (verb == "approve" || !item.Draft)
	default:
		return false
	}
}

func (s *forgeHome) mutationAction(repo forgeRepo, t forgeTarget, mutation, label string) Action {
	a := s.action(repo, t, "review-"+mutation, label)
	switch mutation {
	case "issue-create":
		a.Prompt = `Enter one JSON object, for example {"title":"Describe the problem", "body":"Details"}. Body is optional (up to 8 KiB).`
	case "change-create":
		a.Prompt = `Enter one JSON object, e.g. {"title":"Describe the change", "body":"Details", "source":"feature/my-change", "target":"main"}. Use existing branches in this repository. Body is optional (up to 8 KiB).`
	case "issue-comment", "change-comment":
		a.Prompt = "Enter the comment to publish (up to 8 KiB)."
	}
	return a
}

func forgeInputText(text string, max int, multiline bool) bool {
	return strings.TrimSpace(text) != "" && len(text) <= max && utf8.ValidString(text) && strings.IndexFunc(text, func(r rune) bool {
		return !(multiline && (r == '\n' || r == '\t')) && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r))
	}) < 0
}

func forgeBranch(branch string) bool {
	if len(branch) > 256 || strings.Contains(branch, "..") || strings.HasPrefix(branch, "refs/") {
		return false
	}
	for _, part := range strings.Split(branch, "/") {
		if !forgeSegment.MatchString(part) || strings.HasSuffix(part, ".lock") || strings.HasSuffix(part, ".") {
			return false
		}
	}
	return true
}

type forgeWrite struct {
	method, path string
	head         string
	payload      []byte
}

func (r forgeRepo) prepare(t forgeTarget, item forgeItem, verb, input string, repos map[string]forgeRepo) (forgeWrite, error) {
	w := forgeWrite{method: http.MethodPost, path: r.itemPath(t)}
	params := make(map[string]string, 4)
	switch verb {
	case "create":
		var fields struct {
			Title  string `json:"title"`
			Body   string `json:"body"`
			Source string `json:"source"`
			Target string `json:"target"`
		}
		if json.Unmarshal([]byte(input), &fields, json.RejectUnknownMembers(true)) != nil || !forgeInputText(fields.Title, 256, false) ||
			(fields.Body != "" && !forgeInputText(fields.Body, forgeBodyMax, true)) {
			return forgeWrite{}, errors.New("Use one JSON object with a non-empty title (up to 256 bytes) and optional body (up to 8 KiB).")
		}
		w.path, params["title"] = r.path(t), fields.Title
		body, source, target := "body", "head", "base"
		if r.Provider == "gitlab" {
			body, source, target = "description", "source_branch", "target_branch"
		}
		if fields.Body != "" {
			params[body] = fields.Body
		}
		if t.kind == "change" {
			if !forgeBranch(fields.Source) || !forgeBranch(fields.Target) || fields.Source == fields.Target {
				return forgeWrite{}, errors.New("Enter two distinct branch names in this repository as source and target.")
			}
			params[source], params[target] = fields.Source, fields.Target
		} else if fields.Source != "" || fields.Target != "" {
			return forgeWrite{}, errors.New("Source and target branches are only for pull or merge requests.")
		}
	case "comment":
		if !forgeInputText(input, forgeBodyMax, true) {
			return forgeWrite{}, errors.New("Enter a non-empty comment up to 8 KiB without control characters.")
		}
		w.path, params["body"] = r.commentPath(t), input
	case "close", "reopen":
		if r.Provider == "gitlab" {
			w.method, params["state_event"] = http.MethodPut, verb
		} else {
			w.method, params["state"] = http.MethodPatch, "closed"
			if verb == "reopen" {
				params["state"] = "open"
			}
		}
	case "approve":
		w.head = item.Head.SHA
		if r.Provider == "gitlab" {
			w.path, params["sha"] = w.path+"/approve", item.Head.SHA
		} else {
			w.path, params["event"], params["commit_id"] = w.path+"/reviews", "APPROVE", item.Head.SHA
		}
	case "merge":
		w.method, w.path, params["sha"] = http.MethodPut, w.path+"/merge", item.Head.SHA
		if r.Provider == "github" {
			params["merge_method"] = "merge"
		}
	default:
		return forgeWrite{}, ErrInvalid
	}
	if verb != "create" && verb != "comment" && input != "" {
		return forgeWrite{}, ErrInvalid
	}
	for _, value := range params {
		for _, configured := range repos {
			if configured.Token != "" && strings.Contains(value, configured.Token) {
				return forgeWrite{}, errors.New("The mutation input contains a configured forge credential and cannot be published.")
			}
		}
	}
	w.payload, _ = json.Marshal(params, json.Deterministic(true), jsontext.Multiline(true))
	return w, nil
}

type forgeReview struct {
	selection Request
	write     forgeWrite
	preview   string
	expires   time.Time
	started   bool
	outcome   Page
	finished  bool
}

func (s *forgeHome) review(ctx context.Context, repos map[string]forgeRepo, repo forgeRepo, t forgeTarget, req Request, mutation string) (Page, error) {
	kind, verb, _ := strings.Cut(mutation, "-")
	if t.kind != kind || !slices.Contains(repo.Mutations, mutation) {
		return Page{}, forgeChanged
	}
	var item forgeItem
	var err error
	text := repo.heading(t.alias)
	destination := "new " + repo.kind(t.kind)
	if verb != "create" {
		item, err = repo.item(ctx, t)
		if err != nil {
			return Page{}, err
		}
		if !repo.canMutate(item, verb) || item.revision() != t.revision {
			return Page{}, errors.New("The remote item changed. Inspect it again before reviewing a write.")
		}
		text += "\n\n" + repo.describe(t, item)
		destination = repo.itemLabel(t)
	}
	w, err := repo.prepare(t, item, verb, req.Input, repos)
	if err != nil {
		return Page{}, err
	}
	shown, truncated := mcpSafeText(string(w.payload), 56<<10)
	if truncated {
		return Page{}, errors.New("The write is too large to review exactly. Shorten the input and try again.")
	}
	req.Input = "" // Only the reviewed wire payload is needed for dispatch.
	text += fmt.Sprintf("\n\nPending: %s %s\nRequest: %s %s\n\nExact JSON to publish:\n%s", verb, destination, w.method, repo.render(w.path, 1536), shown)
	if verb == "create" && t.kind == "change" {
		text += "\n\nThe forge resolves these branch names when it creates the change. This does not merge code."
	}
	key, err := s.remember(forgeReview{selection: req, write: w, preview: text})
	if err != nil {
		return Page{}, err
	}
	return s.preview(repo, t, key, verb, text), nil
}

func (s *forgeHome) preview(repo forgeRepo, t forgeTarget, key, verb, text string) Page {
	return Page{Text: text, Actions: []Action{
		{Label: "Publish reviewed " + verb, Op: "apply", Key: key, Confirm: "Send exactly this reviewed request to the shown repository and account? This can change the remote forge."},
		{Label: "Repository menu", Op: "repository", Key: s.key(repo, "repository", forgeTarget{alias: t.alias})},
	}}
}

func (s *forgeHome) recent(repos map[string]forgeRepo) Page {
	page := Page{Text: "Recent Forge decisions\n\nOpen a decision to continue its review or inspect its outcome. This does not send a write."}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for key, entry := range s.reviews {
		if entry.expired(now) {
			continue
		}
		repo, t, err := s.selectTarget(repos, entry.selection.Op, entry.selection.Key)
		if err != nil {
			continue
		}
		verb := forgeVerb(entry.selection)
		destination := "new " + repo.kind(t.kind)
		if t.number != 0 {
			destination = repo.itemLabel(t)
		}
		status := "pending"
		if entry.finished {
			status = "outcome"
		} else if entry.started {
			status = "in progress"
		}
		label := fmt.Sprintf("%s · %s %s · %s", t.alias, verb, destination, status)
		page.Actions = append(page.Actions, Action{Label: label, Op: "outcome", Key: key})
	}
	slices.SortFunc(page.Actions, func(a, b Action) int {
		if order := strings.Compare(a.Label, b.Label); order != 0 {
			return order
		}
		return strings.Compare(a.Key, b.Key)
	})
	if len(page.Actions) == 0 {
		page.Text += "\n\nNo recent decisions are available."
	}
	return page
}

func forgeVerb(sel Request) string {
	_, verb, _ := strings.Cut(strings.TrimPrefix(sel.Op, "review-"), "-")
	return verb
}

func (entry *forgeReview) expired(now time.Time) bool {
	return (!entry.started || entry.finished) && !now.Before(entry.expires)
}

func (s *forgeHome) remember(review forgeReview) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return "", ErrDisabled
	}
	now := time.Now()
	for key, entry := range s.reviews {
		if entry.expired(now) {
			delete(s.reviews, key)
		}
	}
	if len(s.reviews) >= 64 {
		return "", errors.New("Too many recent Forge decisions. Wait for an existing review to expire.")
	}
	key := rand.Text()
	review.expires = now.Add(5 * time.Minute)
	s.reviews[key] = &review
	return key, nil
}

func (s *forgeHome) apply(ctx context.Context, root *os.Root, repos map[string]forgeRepo, req Request) (Page, error) {
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		return Page{}, ErrDisabled
	}
	entry := s.reviews[req.Key]
	if entry == nil || entry.expired(time.Now()) {
		s.mu.Unlock()
		return Page{}, errors.New("Unknown or expired Forge review. Check the remote state before preparing another write.")
	}
	repo, t, err := s.selectTarget(repos, entry.selection.Op, entry.selection.Key)
	if err != nil {
		s.mu.Unlock()
		return Page{}, err
	}
	if entry.finished {
		page := entry.outcome
		s.mu.Unlock()
		return page, nil
	}
	if entry.started {
		s.mu.Unlock()
		return Page{Text: "The Forge decision is in progress. No additional write was sent.", Actions: []Action{{Label: "Check outcome", Op: "outcome", Key: req.Key}}}, nil
	}
	if req.Op == "outcome" {
		page := s.preview(repo, t, req.Key, forgeVerb(entry.selection), entry.preview)
		s.mu.Unlock()
		return page, nil
	}
	entry.started = true
	s.mu.Unlock()

	page := s.dispatch(ctx, root, repo, t, entry.selection, entry.write)
	s.mu.Lock()
	entry.finished, entry.outcome, entry.expires = true, page, time.Now().Add(5*time.Minute)
	entry.preview, entry.write = "", forgeWrite{}
	s.mu.Unlock()
	return page, nil
}

func (s *forgeHome) dispatch(ctx context.Context, root *os.Root, repo forgeRepo, t forgeTarget, sel Request, w forgeWrite) Page {
	verb := forgeVerb(sel)
	page := Page{Text: repo.heading(t.alias), Actions: []Action{s.action(repo, forgeTarget{alias: t.alias}, "repository", "Repository menu")}}
	if verb != "create" {
		item, err := repo.item(ctx, t)
		if err != nil {
			page.Text += "\n\nForge write not sent: " + err.Error()
			return page
		}
		if !repo.canMutate(item, verb) || item.revision() != t.revision {
			page.Text += "\n\nForge write not sent: the item changed since review. Inspect the current item and review it again."
			return page
		}
	}
	// A read before dispatch may have given the owner time to revoke or edit
	// the configuration. Keep the original destination rather than retargeting.
	repos, err := loadForge(root)
	if err == nil {
		_, _, err = s.selectTarget(repos, sel.Op, sel.Key)
	}
	if err != nil || s.ctx.Err() != nil || ctx.Err() != nil {
		page.Text += "\n\nForge write not sent: access changed or the request expired before dispatch."
		return page
	}
	for _, configured := range repos {
		if configured.Token != "" && bytes.Contains(w.payload, []byte(configured.Token)) {
			page.Text += "\n\nForge write not sent: its input matches a currently configured credential."
			return page
		}
	}
	var result struct {
		ID       int64  `json:"id"`
		Number   int    `json:"number"`
		IID      int    `json:"iid"`
		State    string `json:"state"`
		Merged   bool   `json:"merged"`
		CommitID string `json:"commit_id"`
	}
	status, err := repo.request(ctx, w.method, w.path, w.payload, &result)
	if err != nil {
		if status >= 400 && status < 500 && status != http.StatusRequestTimeout {
			page.Text += "\n\nForge rejected the reviewed write: " + err.Error() + ". It was not retried."
		} else {
			page.Text += "\n\nForge write outcome uncertain: " + err.Error() + ". Check the remote state before preparing another write; no retry was sent."
		}
		return page
	}
	if repo.Provider == "gitlab" {
		result.Number = result.IID
		if result.State == "opened" {
			result.State = "open"
		}
	}
	switch verb {
	case "create":
		if result.ID > 0 && result.Number > 0 {
			t.number = result.Number
		}
	case "close", "reopen":
		want := "closed"
		if verb == "reopen" {
			want = "open"
		}
		if result.Number == t.number && result.State == want {
			break
		}
		page.Text += "\n\nThe forge acknowledged the request but did not confirm the requested state. Check upstream; no retry was sent."
		return page
	case "merge":
		if repo.Provider == "github" && !result.Merged || repo.Provider == "gitlab" && (result.Number != t.number || result.State != "merged") {
			page.Text += "\n\nThe forge did not report a completed merge. Check upstream; no retry was sent."
			return page
		}
	case "approve":
		if result.ID <= 0 || repo.Provider == "github" && (result.CommitID != w.head || result.State != "APPROVED") ||
			repo.Provider == "gitlab" && result.Number != t.number {
			page.Text += "\n\nThe forge did not confirm the approval. Check upstream; no retry was sent."
			return page
		}
	case "comment":
		if result.ID <= 0 {
			page.Text += "\n\nThe forge did not confirm publication of the comment. Check upstream; no retry was sent."
			return page
		}
	}
	if t.number <= 0 {
		page.Text += "\n\nThe forge acknowledged creation but did not return an item number. Check the repository before trying again."
		return page
	}
	page.Text += "\n\nForge accepted the reviewed " + verb + " for " + repo.itemLabel(t) + "."
	t.page, t.revision = 1, ""
	page.Actions = append([]Action{s.action(repo, t, "item", "Open "+repo.itemLabel(t))}, page.Actions...)
	return page
}
