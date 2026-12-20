package builtin

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"strings"
	"testing"
	"unicode/utf8"

	"tuktuk/internal/home"
	"tuktuk/internal/workspace"
)

func newFilesTestHost(t *testing.T) Host {
	t.Helper()
	t.Setenv("TUKTUK_PROFILE", "connected")
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return Host{Root: root}
}

func writeFilesTestConfig(t *testing.T, host Host, url, models, grants string) {
	t.Helper()
	config := fmt.Sprintf(`{"accounts":{"local":{"mode":"local","url":%q,"models":%s,"workspaces":%s}}}`, url, models, grants)
	if err := home.Atomic(host.Root, "models.json", []byte(config)); err != nil {
		t.Fatal(err)
	}
}

func stageFilesTestFile(t *testing.T, host Host, name, text string) {
	t.Helper()
	name = "workspaces/" + name
	if err := host.Root.MkdirAll(path.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := host.Root.WriteFile(name, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func filesTestOpen(t *testing.T, host Host, action Action) Page {
	t.Helper()
	page, err := filesPlugin.Open(t.Context(), host, Request{Op: action.Op, Key: action.Key})
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func requireFilesDenial(t *testing.T, host Host, op, key string, want error) {
	t.Helper()
	page, err := filesPlugin.Open(t.Context(), host, Request{Op: op, Key: key})
	if !errors.Is(err, want) || page.Text != "" || page.Context != "" || len(page.Actions) != 0 {
		t.Fatalf("%s %q: got page %+v and error %v; want denied (%v)", op, key, page, err, want)
	}
}

func TestFilesBrowseOnlyReadableApprovedPaths(t *testing.T) {
	host := newFilesTestHost(t)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("File Explorer called the model provider: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(provider.Close)
	writeFilesTestConfig(t, host, provider.URL+"/v1", `["demo/build:1","search-only"]`, `{
		"demo/build:1":{"id":"staged","files":["nested/readme.txt","leaf-link.txt","branch-link/secret.txt","missing/gone.txt","binary.txt"],"tools":["read_file"]},
		"search-only":{"id":"staged","files":["unapproved/secret.txt"],"tools":["search"]}
	}`)
	stageFilesTestFile(t, host, "staged/nested/readme.txt", strings.Repeat("界", 2300)+"PRIVATE AFTER PREVIEW")
	stageFilesTestFile(t, host, "staged/unapproved/secret.txt", "not granted")
	stageFilesTestFile(t, host, "staged/nested/other.txt", "not granted")
	stageFilesTestFile(t, host, "staged/binary.txt", "NUL\x00text")
	for link, target := range map[string]string{
		"leaf-link.txt": "unapproved/secret.txt", "branch-link": "unapproved",
	} {
		if err := host.Root.Symlink(target, "workspaces/staged/"+link); err != nil {
			t.Fatal(err)
		}
	}
	workspaces := filesTestOpen(t, host, Action{Op: "open"})
	if len(workspaces.Actions) != 1 || !strings.Contains(workspaces.Actions[0].Label, "demo/build:1") {
		t.Fatalf("only the read grant should be listed: %+v", workspaces.Actions)
	}
	root := filesTestOpen(t, host, workspaces.Actions[0])
	if len(root.Actions) != 1 || root.Actions[0].Label != "nested/" {
		t.Fatalf("only a directory containing a readable approved file should be listed: %+v", root.Actions)
	}
	nested := filesTestOpen(t, host, root.Actions[0])
	if len(nested.Actions) != 2 || nested.Actions[0].Label != "readme.txt" || nested.Actions[1].Op != "browse" {
		t.Fatalf("only the explicitly approved file should be listed: %+v", nested.Actions)
	}
	preview := filesTestOpen(t, host, nested.Actions[0])
	if got := filesTestOpen(t, host, preview.Actions[0]); got.Text != nested.Text {
		t.Fatal("up from preview did not return to the approved parent directory")
	}
	_, text, ok := strings.Cut(preview.Text, "\n\n")
	if !ok || !utf8.ValidString(text) || len(text) > workspace.MaxResultBytes || !strings.HasPrefix(text, "界界") ||
		!strings.HasSuffix(text, "\n[truncated]") || strings.Contains(text, "PRIVATE AFTER PREVIEW") || preview.Context != "" {
		t.Fatalf("expected a bounded UTF-8 preview only, got %d bytes", len(text))
	}

	const scope = "local|demo/build:1|staged|"
	for _, key := range []string{"../models.json", "nested/../unapproved/secret.txt", "/models.json", "nested//readme.txt", "nested/./readme.txt", `nested\readme.txt`} {
		requireFilesDenial(t, host, "read", scope+key, errFilesRequest)
	}
	for _, key := range []string{"unapproved/secret.txt", "nested/other.txt", "leaf-link.txt", "branch-link/secret.txt", "binary.txt"} {
		requireFilesDenial(t, host, "read", scope+key, errFilesUnavailable)
	}
	requireFilesDenial(t, host, "browse", scope+"unapproved", errFilesUnavailable)
	requireFilesDenial(t, host, "read", "local|search-only|staged|unapproved/secret.txt", errFilesUnavailable)

	// A file may change after a browse. The saved action still has to pin a
	// safe inode, not follow a replacement symlink inside the same stage.
	if err := host.Root.Remove("workspaces/staged/nested/readme.txt"); err != nil {
		t.Fatal(err)
	}
	if err := host.Root.Symlink("other.txt", "workspaces/staged/nested/readme.txt"); err != nil {
		t.Fatal(err)
	}
	requireFilesDenial(t, host, nested.Actions[0].Op, nested.Actions[0].Key, errFilesUnavailable)
	requireFilesDenial(t, host, root.Actions[0].Op, root.Actions[0].Key, errFilesUnavailable)
}

func TestFilesRevocationInvalidatesSavedActions(t *testing.T) {
	host := newFilesTestHost(t)
	const url = "http://127.0.0.1:1/v1"
	const models = `["demo"]`
	const original = `{"demo":{"id":"staged","files":["approved.txt"],"tools":["read_file"]}}`
	stageFilesTestFile(t, host, "staged/approved.txt", "original staged copy")
	stageFilesTestFile(t, host, "staged/replacement.txt", "another file")
	stageFilesTestFile(t, host, "replacement/approved.txt", "replacement workspace")
	writeFilesTestConfig(t, host, url, models, original)
	workspaces := filesTestOpen(t, host, Action{Op: "open"})
	if len(workspaces.Actions) != 1 {
		t.Fatalf("expected initial workspace, got %+v", workspaces.Actions)
	}
	root := filesTestOpen(t, host, workspaces.Actions[0])
	if len(root.Actions) != 1 {
		t.Fatalf("expected initial file action, got %+v", root.Actions)
	}
	file := root.Actions[0]
	for _, tc := range []struct {
		name, grants string
		browseDenied bool
	}{
		{"file", `{"demo":{"id":"staged","files":["replacement.txt"],"tools":["read_file"]}}`, false},
		{"tool", `{"demo":{"id":"staged","files":["approved.txt"],"tools":["search"]}}`, true},
		{"workspace", `{}`, true},
		{"replaced-workspace", `{"demo":{"id":"replacement","files":["approved.txt"],"tools":["read_file"]}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFilesTestConfig(t, host, url, models, tc.grants)
			requireFilesDenial(t, host, file.Op, file.Key, errFilesUnavailable)
			if tc.browseDenied {
				action := workspaces.Actions[0]
				requireFilesDenial(t, host, action.Op, action.Key, errFilesUnavailable)
			}
		})
	}
}

func TestFilesWorkspaceListPaginatesAndOffersSetup(t *testing.T) {
	host := newFilesTestHost(t)
	empty := filesTestOpen(t, host, Action{Op: "open"})
	if len(empty.Actions) != 0 || !strings.Contains(empty.Text, "models.json") || !strings.Contains(empty.Text, "read_file") {
		t.Fatalf("missing configuration should produce setup guidance: %+v", empty)
	}
	const count = 102
	models := make([]string, 0, count)
	grants := make([]string, 0, count)
	for i := range count {
		name := fmt.Sprintf("demo-%03d", i)
		models = append(models, fmt.Sprintf("%q", name))
		grants = append(grants, fmt.Sprintf(`%q:{"id":"staged","files":["readme.txt"],"tools":["read_file"]}`, name))
	}
	writeFilesTestConfig(t, host, "http://127.0.0.1:1/v1", "["+strings.Join(models, ",")+"]", "{"+strings.Join(grants, ",")+"}")
	page := filesTestOpen(t, host, Action{Op: "open"})
	if len(page.Actions) != 100 || page.Actions[99].Op != "more" {
		t.Fatalf("first page should offer continuation: %d actions", len(page.Actions))
	}
	next := filesTestOpen(t, host, page.Actions[99])
	all := append(page.Actions[:99:99], next.Actions...)
	if len(all) != count {
		t.Fatalf("pagination lost entries: %d, want %d", len(all), count)
	}
	for i, action := range all {
		expected := fmt.Sprintf("local|demo-%03d|staged|", i)
		if action.Op != "browse" || action.Key != expected {
			t.Fatalf("entry %d: %+v, want browse %q", i, action, expected)
		}
	}
}

func TestFilesSearchAndReviewedEditRespectScopeAndRevision(t *testing.T) {
	host := newFilesTestHost(t)
	const url = "http://127.0.0.1:1/v1"
	const models = `["demo"]`
	configure := func(tools string) {
		writeFilesTestConfig(t, host, url, models, `{"demo":{"id":"staged","files":["approved.txt"],"tools":`+tools+`}}`)
	}
	stageFilesTestFile(t, host, "staged/approved.txt", "visible search match\nold text\n")
	stageFilesTestFile(t, host, "staged/hidden.txt", "SECRET search match\nold text\n")
	configure(`["read_file"]`)
	const scope = "local|demo|staged|"
	request := func(op, key, input string) (Page, error) {
		t.Helper()
		return openFiles(t.Context(), host, Request{Op: op, Key: key, Input: input})
	}
	const replacement = `{"old":"old text","new":"reviewed edit"}`
	for _, req := range []Request{
		{Op: "search", Key: scope, Input: "search match"},
		{Op: "review-edit", Key: scope + "approved.txt", Input: replacement},
	} {
		if _, err := request(req.Op, req.Key, req.Input); !errors.Is(err, errFilesUnavailable) {
			t.Fatalf("read-only grant permitted %s: %v", req.Op, err)
		}
	}
	configure(`["read_file","search","edit_file"]`)
	search, err := request("search", scope, "search match")
	if err != nil || !strings.Contains(search.Text, "approved.txt:1: visible search match") || strings.Contains(search.Text, "SECRET") {
		t.Fatalf("search escaped its approved scope or missed the match: %+v %v", search, err)
	}
	if _, err := request("review-edit", scope+"hidden.txt", replacement); err == nil {
		t.Fatal("review permitted an unapproved file")
	}
	review := func() Action {
		t.Helper()
		p, err := request("review-edit", scope+"approved.txt", replacement)
		if err != nil || !strings.Contains(p.Text, `Before: "old text"`) || !strings.Contains(p.Text, `After:  "reviewed edit"`) || len(p.Actions) == 0 || p.Actions[0].Confirm == "" {
			t.Fatalf("did not produce the exact review and confirmation: %+v %v", p, err)
		}
		return p.Actions[0]
	}
	expectFile := func(want string) {
		t.Helper()
		if got, err := host.Root.ReadFile("workspaces/staged/approved.txt"); err != nil || string(got) != want {
			t.Fatalf("unexpected staged contents: %q %v", got, err)
		}
	}
	approval := review()
	expectFile("visible search match\nold text\n")
	stageFilesTestFile(t, host, "staged/approved.txt", "stale but old text still exists\n")
	if _, err := request(approval.Op, approval.Key, ""); !errors.Is(err, workspace.ErrStale) {
		t.Fatalf("a stale edit was applicable: %v", err)
	}
	expectFile("stale but old text still exists\n")
	approval = review()
	configure(`["read_file","search"]`)
	if _, err := request(approval.Op, approval.Key, ""); !errors.Is(err, errFilesUnavailable) {
		t.Fatalf("a revoked edit was applicable: %v", err)
	}
	configure(`["read_file","search","edit_file"]`)
	approval = review()
	if _, err := request(approval.Op, approval.Key, ""); err != nil {
		t.Fatal(err)
	}
	expectFile("stale but reviewed edit still exists\n")
	if _, err := request(approval.Op, approval.Key, ""); !errors.Is(err, errCheckoutReview) {
		t.Fatalf("edit confirmation could be replayed: %v", err)
	}
}
