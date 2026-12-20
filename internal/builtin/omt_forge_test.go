package builtin

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

const forgeFixtureToken = "fixture-token-not-a-credential"

func forgeFixtureHome(t *testing.T, repo forgeRepo) Host {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := Host{Root: root}
	forgeFixtureConfig(t, host, repo)
	setForgeEnabled(host, true)
	t.Cleanup(func() {
		setForgeEnabled(host, false)
		root.Close()
	})
	return host
}

func forgeFixtureConfig(t *testing.T, host Host, repo forgeRepo) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"repositories": map[string]forgeRepo{"team": repo}})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Root.WriteFile(forgeConfig, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func forgeRun(t *testing.T, host Host, op, key, input string) Page {
	t.Helper()
	page, err := openForge(t.Context(), host, Request{Op: op, Key: key, Input: input})
	if err != nil {
		t.Fatalf("%s: %v", op, err)
	}
	return page
}

func forgeChoice(t *testing.T, page Page, op string) Action {
	t.Helper()
	for _, action := range page.Actions {
		if action.Op == op {
			return action
		}
	}
	t.Fatalf("missing %s action on page: %s", op, page.Text)
	return Action{}
}

func forgeFollow(t *testing.T, host Host, page Page, op, input string) Page {
	t.Helper()
	return forgeRun(t, host, op, forgeChoice(t, page, op).Key, input)
}

func forgeFixtureBody(t *testing.T, r *http.Request, expect map[string]string) {
	t.Helper()
	data, err := io.ReadAll(r.Body)
	var body map[string]string
	if err != nil || json.Unmarshal(data, &body) != nil || len(body) != len(expect) {
		t.Errorf("invalid %s body: %s", r.URL.EscapedPath(), data)
		return
	}
	for field, value := range expect {
		if body[field] != value {
			t.Errorf("%s field %s was %q, want %q", r.URL.EscapedPath(), field, body[field], value)
		}
	}
}

func TestForgeGitHubIssueConversationAndReviewedWrite(t *testing.T) {
	const comment = "One line.\nThen a second line."
	var requests, writes atomic.Int32
	var closed atomic.Bool
	const issue = `/repos/acme/notes/issues/7`
	const list = `/repos/acme/notes/issues`
	const item = `{"id":130,"number":7,"title":"Missing notes","body":"Text from the forge","state":%q,"updated_at":"2026-01-15T18:00:00Z","user":{"login":"reader"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+forgeFixtureToken || r.Header.Get("PRIVATE-TOKEN") != "" {
			t.Error("GitHub credential used the wrong header")
		}
		state := "open"
		if closed.Load() {
			state = "closed"
		}
		switch r.Method + " " + r.URL.Path {
		case "GET " + list:
			if r.URL.Query().Get("state") != "open" || r.URL.Query().Get("per_page") != "20" {
				t.Errorf("unexpected GitHub list query: %s", r.URL.RawQuery)
			}
			fmt.Fprintf(w, `[%s,{"id":131,"number":9,"title":"Not an issue","state":"open","pull_request":{"url":"https://unused.invalid"}}]`, fmt.Sprintf(item, state))
		case "GET " + issue:
			fmt.Fprintf(w, item, state)
		case "GET " + issue + "/comments":
			fmt.Fprintf(w, `[{"user":{"login":"author"},"body":"visible note %s\u001b[2J"}]`, forgeFixtureToken)
		case "POST " + issue + "/comments":
			writes.Add(1)
			forgeFixtureBody(t, r, map[string]string{"body": comment})
			fmt.Fprint(w, `{"id":987}`)
		case "PATCH " + issue:
			writes.Add(1)
			next := "closed"
			if closed.Swap(!closed.Load()) {
				next = "open"
			}
			forgeFixtureBody(t, r, map[string]string{"state": next})
			fmt.Fprintf(w, item, next)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	host := forgeFixtureHome(t, forgeRepo{
		Provider: "github", Repository: "acme/notes", API: srv.URL, Token: forgeFixtureToken, Account: "Notes bot",
		Mutations: []string{"issue-comment", "issue-close", "issue-reopen"},
	})
	open := forgeRun(t, host, "open", "", "")
	menu := forgeFollow(t, host, open, "repository", "")
	if requests.Load() != 0 {
		t.Fatal("opening Forge or the repository menu sent a request")
	}
	listPage := forgeFollow(t, host, menu, "list-open", "")
	if strings.Contains(listPage.Text, "Not an issue") || !strings.Contains(listPage.Text, "Missing notes") {
		t.Fatalf("incorrect listing: %s", listPage.Text)
	}
	detail := forgeFollow(t, host, listPage, "item", "")
	if !strings.Contains(detail.Text, "Text from the forge") {
		t.Fatalf("missing issue body: %s", detail.Text)
	}
	conversation := forgeFollow(t, host, detail, "comments", "")
	if !strings.Contains(conversation.Text, "visible note [redacted]") || strings.ContainsAny(conversation.Text, "\x1b") || strings.Contains(conversation.Text, forgeFixtureToken) || conversation.Context != "" {
		t.Fatalf("unsafe or missing conversation preview: %q", conversation.Text)
	}
	review := forgeFollow(t, host, detail, "review-issue-comment", comment)
	apply := forgeChoice(t, review, "apply")
	if apply.Confirm == "" || !strings.Contains(review.Text, "Notes bot") || !strings.Contains(review.Text, `One line.\nThen a second line.`) || writes.Load() != 0 {
		t.Fatalf("review did not bind the comment, account and approval: %s", review.Text)
	}
	decisions := forgeFollow(t, host, open, "decisions", "")
	if reopened := forgeFollow(t, host, decisions, "outcome", ""); reopened.Text != review.Text || writes.Load() != 0 {
		t.Fatalf("pending review did not reopen without writing: %s", reopened.Text)
	}
	applied := forgeRun(t, host, "apply", apply.Key, "")
	if !strings.Contains(applied.Text, "accepted the reviewed comment for issue #7") || writes.Load() != 1 {
		t.Fatalf("comment mutation failed: %s", applied.Text)
	}
	if second := forgeRun(t, host, "apply", apply.Key, ""); second.Text != applied.Text || writes.Load() != 1 {
		t.Fatalf("duplicate did not recover the same outcome: %s", second.Text)
	}
	reviewClose := forgeFollow(t, host, detail, "review-issue-close", "")
	closedPage := forgeFollow(t, host, forgeFollow(t, host, reviewClose, "apply", ""), "item", "")
	reviewReopen := forgeFollow(t, host, closedPage, "review-issue-reopen", "")
	if result := forgeFollow(t, host, reviewReopen, "apply", ""); !strings.Contains(result.Text, "accepted the reviewed reopen") || closed.Load() || writes.Load() != 3 {
		t.Fatalf("issue did not reopen: %s", result.Text)
	}
}

func TestForgeGitHubPullApprovalAndMerge(t *testing.T) {
	const base = "/repos/acme/.github/pulls"
	const pull = base + "/4"
	head := strings.Repeat("d", 40)
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET " + base:
			fmt.Fprint(w, `[{"number":4,"title":"Template update","state":"open"}]`)
		case "GET " + pull:
			fmt.Fprintf(w, `{"id":51,"number":4,"title":"Template update","state":"open","updated_at":"2026-03-02T14:00:00Z","head":{"ref":"topic","sha":%q,"repo":{"full_name":"fork/.github"}},"base":{"ref":"main","sha":%q}}`, head, strings.Repeat("e", 40))
		case "GET " + pull + "/files":
			fmt.Fprint(w, `[{"filename":"CONTRIBUTING.md","status":"modified","patch":"@@\n+new instructions"}]`)
		case "POST " + pull + "/reviews":
			writes.Add(1)
			forgeFixtureBody(t, r, map[string]string{"commit_id": head, "event": "APPROVE"})
			fmt.Fprintf(w, `{"id":52,"commit_id":%q,"state":"APPROVED"}`, head)
		case "PUT " + pull + "/merge":
			writes.Add(1)
			forgeFixtureBody(t, r, map[string]string{"sha": head, "merge_method": "merge"})
			fmt.Fprint(w, `{"merged":true}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	host := forgeFixtureHome(t, forgeRepo{
		Provider: "github", Repository: "acme/.github", API: srv.URL, Token: forgeFixtureToken, Account: "Review bot",
		Mutations: []string{"change-approve", "change-merge"},
	})
	menu := forgeFollow(t, host, forgeRun(t, host, "open", "", ""), "repository", "")
	var list Action
	for _, action := range menu.Actions {
		if action.Op == "list-open" && strings.Contains(action.Label, "pull request") {
			list = action
		}
	}
	listPage := forgeRun(t, host, list.Op, list.Key, "")
	detail := forgeFollow(t, host, listPage, "item", "")
	files := forgeFollow(t, host, detail, "files", "")
	if !strings.Contains(files.Text, "fork/.github") || !strings.Contains(files.Text, "+new instructions") {
		t.Fatalf("fork identity or patch not shown: %s", files.Text)
	}
	approval := forgeFollow(t, host, files, "review-change-approve", "")
	merge := forgeFollow(t, host, files, "review-change-merge", "")
	if writes.Load() != 0 || !strings.Contains(approval.Text, head) || !strings.Contains(merge.Text, head) {
		t.Fatalf("approval and merge were not staged for the displayed head: %s\n%s", approval.Text, merge.Text)
	}
	if result := forgeFollow(t, host, approval, "apply", ""); !strings.Contains(result.Text, "accepted the reviewed approve") {
		t.Fatalf("GitHub pull request approval failed: %s", result.Text)
	}
	if result := forgeFollow(t, host, merge, "apply", ""); !strings.Contains(result.Text, "accepted the reviewed merge") || writes.Load() != 2 {
		t.Fatalf("GitHub merge failed: %s", result.Text)
	}
}

func TestForgeGitLabProjectScopeAndRevisionPinnedMutations(t *testing.T) {
	const project = "/api/v4/projects/group%2Fsub%2Fnotes"
	const change = project + "/merge_requests/9"
	head := strings.Repeat("b", 40)
	next := strings.Repeat("c", 40)
	var revision atomic.Bool
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != forgeFixtureToken || r.Header.Get("Authorization") != "" {
			t.Error("GitLab credential used the wrong header")
		}
		sha := head
		if revision.Load() {
			sha = next
		}
		switch r.Method + " " + r.URL.EscapedPath() {
		case "GET " + change:
			fmt.Fprintf(w, `{"id":205,"iid":9,"state":"opened","title":"Review me","updated_at":"2026-01-01T00:00:00Z","sha":%q,"diff_refs":{"head_sha":%q,"start_sha":"target"},"source_branch":"topic","target_branch":"main","author":{"username":"reviewer"}}`, sha, sha)
		case "GET " + change + "/diffs":
			fmt.Fprint(w, `[{"new_path":"notes.txt","old_path":"old.txt","renamed_file":true,"diff":"@@\n+added line"}]`)
		case "POST " + change + "/approve":
			writes.Add(1)
			forgeFixtureBody(t, r, map[string]string{"sha": head})
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":205,"iid":9,"user_has_approved":true}`)
		case "POST " + project + "/issues":
			writes.Add(1)
			forgeFixtureBody(t, r, map[string]string{"title": "New issue", "description": "Details"})
			fmt.Fprint(w, `{"id":122,"iid":11}`)
		case "POST " + project + "/merge_requests":
			writes.Add(1)
			forgeFixtureBody(t, r, map[string]string{"title": "New change", "source_branch": "topic/new", "target_branch": "main"})
			fmt.Fprint(w, `{"id":206,"iid":10}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	host := forgeFixtureHome(t, forgeRepo{
		Provider: "gitlab", Repository: "group/sub/notes", API: srv.URL + "/api/v4", Token: forgeFixtureToken, Account: "Review bot",
		Mutations: []string{"issue-create", "change-create", "change-approve", "change-merge"},
	})
	menu := forgeFollow(t, host, forgeRun(t, host, "open", "", ""), "repository", "")
	issue := forgeFollow(t, host, menu, "review-issue-create", `{"title":"New issue","body":"Details"}`)
	if result := forgeFollow(t, host, issue, "apply", ""); !strings.Contains(result.Text, "issue #11") {
		t.Fatalf("GitLab issue creation did not report the IID: %s", result.Text)
	}
	newChange := forgeFollow(t, host, menu, "review-change-create", `{"title":"New change","source":"topic/new","target":"main"}`)
	if result := forgeFollow(t, host, newChange, "apply", ""); !strings.Contains(result.Text, "merge request !10") {
		t.Fatalf("GitLab merge request creation did not report the IID: %s", result.Text)
	}
	var find Action
	for _, action := range menu.Actions {
		if action.Op == "find" && strings.Contains(action.Label, "merge request") {
			find = action
		}
	}
	detail := forgeRun(t, host, "find", find.Key, "9")
	files := forgeFollow(t, host, detail, "files", "")
	if !strings.Contains(files.Text, "+added line") || !strings.Contains(files.Text, "old.txt") {
		t.Fatalf("GitLab diff missing: %s", files.Text)
	}
	approve := forgeFollow(t, host, files, "review-change-approve", "")
	if result := forgeFollow(t, host, approve, "apply", ""); !strings.Contains(result.Text, "accepted the reviewed approve") {
		t.Fatalf("GitLab revision was not approved: %s", result.Text)
	}
	merge := forgeFollow(t, host, files, "review-change-merge", "")
	revision.Store(true)
	result := forgeFollow(t, host, merge, "apply", "")
	if !strings.Contains(result.Text, "write not sent: the item changed") || writes.Load() != 3 {
		t.Fatalf("stale merge was not blocked: %s (%d writes)", result.Text, writes.Load())
	}
}

func TestForgeReviewDuplicateAndRevocation(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if writes.Add(1) != 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	defer close(release)
	repo := forgeRepo{Provider: "github", Repository: "owner/repo", API: srv.URL, Account: "Bot", Token: forgeFixtureToken, Mutations: []string{"issue-create"}}
	host := forgeFixtureHome(t, repo)
	open := forgeRun(t, host, "open", "", "")
	menu := forgeFollow(t, host, open, "repository", "")
	makeReview := func() Action {
		return forgeChoice(t, forgeFollow(t, host, menu, "review-issue-create", `{"title":"Review me"}`), "apply")
	}
	apply := makeReview()
	other := forgeFixtureHome(t, repo)
	if _, err := openForge(t.Context(), other, Request{Op: "apply", Key: apply.Key}); err == nil {
		t.Fatal("review from another home was accepted")
	}
	if _, err := openForge(t.Context(), host, Request{Op: "apply", Key: apply.Key, Input: `{"title":"Different"}`}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("apply accepted replacement input: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type outcome struct {
		page Page
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		page, err := openForge(ctx, host, Request{Op: "apply", Key: apply.Key})
		done <- outcome{page, err}
	}()
	select {
	case <-started:
	case premature := <-done:
		t.Fatalf("write did not reach GitHub: %+v", premature)
	case <-t.Context().Done():
		t.Fatal("write did not reach GitHub")
	}
	duplicate := forgeRun(t, host, "apply", apply.Key, "")
	if !strings.Contains(duplicate.Text, "in progress") || writes.Load() != 1 {
		t.Fatalf("concurrent duplicate tried another write: %s", duplicate.Text)
	}
	cancel()
	out := <-done
	if out.err != nil || !strings.Contains(out.page.Text, "outcome uncertain") {
		t.Fatalf("interruption was not reported as uncertain: %+v", out)
	}
	if replayed := forgeFollow(t, host, duplicate, "outcome", ""); replayed.Text != out.page.Text || writes.Load() != 1 {
		t.Fatalf("uncertain outcome was not recovered without a write: %s", replayed.Text)
	}
	rotated := makeReview()
	repo.Token = "fixture-replacement-token"
	forgeFixtureConfig(t, host, repo)
	if _, err := openForge(t.Context(), host, Request{Op: "apply", Key: rotated.Key}); !errors.Is(err, forgeChanged) {
		t.Fatalf("changed configuration did not invalidate review: %v", err)
	}
	menu = forgeFollow(t, host, forgeRun(t, host, "open", "", ""), "repository", "")
	revoked := makeReview()
	setForgeEnabled(host, false)
	if _, err := openForge(t.Context(), host, Request{Op: "apply", Key: revoked.Key}); !errors.Is(err, ErrDisabled) {
		t.Fatalf("disabled forge did not refuse review: %v", err)
	}
	setForgeEnabled(host, true)
	if _, err := openForge(t.Context(), host, Request{Op: "apply", Key: revoked.Key}); err == nil || writes.Load() != 1 {
		t.Fatalf("re-enabling Forge resurrected a previous review: %v", err)
	}
}

func TestForgeDoesNotFollowRedirectOrExposeCredentials(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Add(1) }))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", target.URL+"/unapproved")
		w.WriteHeader(http.StatusTemporaryRedirect)
		fmt.Fprint(w, forgeFixtureToken)
	}))
	defer srv.Close()
	repo := forgeRepo{Provider: "github", Repository: "owner/repo", API: srv.URL, Account: "Bot", Token: forgeFixtureToken, Mutations: []string{"issue-create"}}
	host := forgeFixtureHome(t, repo)
	menu := forgeFollow(t, host, forgeRun(t, host, "open", "", ""), "repository", "")
	create := forgeChoice(t, menu, "review-issue-create")
	if _, err := openForge(t.Context(), host, Request{Op: create.Op, Key: create.Key, Input: `{"title":"` + forgeFixtureToken + `"}`}); err == nil || strings.Contains(err.Error(), forgeFixtureToken) {
		t.Fatalf("configured credential was not safely rejected: %v", err)
	}
	review := forgeFollow(t, host, menu, "review-issue-create", `{"title":"New issue"}`)
	result := forgeFollow(t, host, review, "apply", "")
	if redirected.Load() != 0 || !strings.Contains(result.Text, "HTTP 307") || strings.Contains(result.Text, forgeFixtureToken) {
		t.Fatalf("unsafe redirect handling: %s", result.Text)
	}
	if err := host.Root.Chmod(forgeConfig, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := openForge(t.Context(), host, Request{Op: "open"}); err == nil {
		t.Fatal("public credential file was accepted")
	}
}
