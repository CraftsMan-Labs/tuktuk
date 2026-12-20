package builtin

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestGitPluginReadsOnlyApprovedCheckout(t *testing.T) {
	repo := gitTestRepo(t)
	other := gitTestRepo(t)
	gitTestWrite(t, other, "outside-secret.txt", "outside repository\n")
	gitTestExec(t, repo, "branch", "feature")
	gitTestExec(t, repo, "update-ref", "refs/remotes/origin/cached", "HEAD")
	gitTestWrite(t, repo, "tracked.txt", "staged contents\n")
	gitTestExec(t, repo, "add", "tracked.txt")
	gitTestWrite(t, repo, "tracked.txt", "unstaged contents\n")
	gitTestWrite(t, repo, "new file.txt", "untracked contents\n")
	gitTestExec(t, repo, "config", "core.worktree", other)
	indexPath := filepath.Join(repo, ".git", "index")
	before, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	root := gitTestGrants(t, map[string]string{"approved": repo})
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(other, ".git", "index"))

	list := gitTestPage(t, root, "open", "")
	if len(list.Actions) != 1 || list.Actions[0].Key != "approved" || list.Actions[0].Op != "repo" || strings.Contains(list.Text, repo) {
		t.Fatalf("unexpected repository selection: %+v", list)
	}
	menu := gitTestPage(t, root, "repo", "approved")
	for _, action := range menu.Actions {
		if action.Key != "approved" || action.Confirm != "" || action.Prompt != "" {
			t.Fatalf("unexpected Git action: %+v", action)
		}
	}
	for _, req := range []Request{
		{Op: "branches", Key: other}, {Op: "status", Key: "../approved"},
		{Op: "staged", Key: "missing"}, {Op: "unstaged", Key: "approved", Input: other},
		{Op: "fetch", Key: "approved"}, {Op: "open", Key: "approved"},
	} {
		if _, err := openGit(t.Context(), Host{Root: root}, req); err == nil || strings.Contains(err.Error(), other) {
			t.Fatalf("request %+v was not safely rejected: %v", req, err)
		}
	}
	branches := gitTestPage(t, root, "branches", "approved").Text
	gitTestContains(t, branches, "* main\n", "  feature\n", "  origin/cached\n")
	status := gitTestPage(t, root, "status", "approved").Text
	gitTestContains(t, status, "MM tracked.txt", `?? "new file.txt"`)
	if strings.Contains(status, "outside-secret.txt") {
		t.Fatal("status escaped the approved checkout")
	}
	staged := gitTestPage(t, root, "staged", "approved").Text
	gitTestContains(t, staged, "-base contents\n", "+staged contents\n")
	if strings.Contains(staged, "unstaged contents") {
		t.Fatal("staged diff included worktree changes")
	}
	unstaged := gitTestPage(t, root, "unstaged", "approved").Text
	gitTestContains(t, unstaged, "-staged contents\n", "+unstaged contents\n")
	if strings.Contains(unstaged, "untracked contents") {
		t.Fatal("unstaged diff included untracked contents")
	}
	after, err := os.ReadFile(indexPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("read-only operations changed the Git index: %v", err)
	}
}

func TestGitPluginDoesNotRunConfiguredHelpers(t *testing.T) {
	repo := gitTestRepo(t)
	gitTestWrite(t, repo, ".gitattributes", "tracked.txt filter=clean=test diff=test\nstream.txt filter=stream\n")
	gitTestWrite(t, repo, "stream.txt", "base stream\n")
	gitTestExec(t, repo, "add", ".gitattributes", "stream.txt")
	gitTestExec(t, repo, "commit", "-qm", "attributes")
	gitTestWrite(t, repo, ".git/check-helper", "#!/bin/sh\nprintf ran > .git/helper-ran\n")
	if err := os.Chmod(filepath.Join(repo, ".git", "check-helper"), 0700); err != nil {
		t.Fatal(err)
	}
	gitTestWrite(t, repo, ".git/helper-config", `[filter "clean=test"]
	clean = .git/check-helper
	required = true
[diff "test"]
	command = .git/check-helper
	textconv = .git/check-helper
`)
	gitTestExec(t, repo, "config", "includeIf.onbranch:main.path", "helper-config")
	gitTestExec(t, repo, "config", "extensions.worktreeConfig", "true")
	gitTestExec(t, repo, "config", "--worktree", "filter.stream.process", ".git/check-helper")
	gitTestExec(t, repo, "config", "--worktree", "filter.stream.required", "true")
	gitTestExec(t, repo, "config", "core.fsmonitor", ".git/check-helper")
	gitTestWrite(t, repo, "tracked.txt", "changed without clean helper\n")
	gitTestWrite(t, repo, "stream.txt", "changed without process helper\n")
	root := gitTestGrants(t, map[string]string{"repo": repo})
	status := gitTestPage(t, root, "status", "repo").Text
	gitTestContains(t, status, " M tracked.txt", " M stream.txt")
	diff := gitTestPage(t, root, "unstaged", "repo").Text
	gitTestContains(t, diff, "+changed without clean helper\n", "+changed without process helper\n")
	if _, err := os.Stat(filepath.Join(repo, ".git", "helper-ran")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("configured Git helper was executed: %v", err)
	}
}

func TestGitPluginBoundsAndSanitizesPatch(t *testing.T) {
	repo := gitTestRepo(t)
	gitTestWrite(t, repo, "tracked.txt", "\x1b[31mfirst line\n"+strings.Repeat("new lines in a large changed file\n", 3500))
	root := gitTestGrants(t, map[string]string{"repo": repo})
	patch := gitTestPage(t, root, "unstaged", "repo").Text
	gitTestContains(t, patch, "diff --git a/tracked.txt b/tracked.txt", "first line", "[Git output truncated.]")
	if len(patch) > 64<<10 || !utf8.ValidString(patch) || strings.ContainsRune(patch, '\x1b') {
		t.Fatalf("invalid bounded patch (length %d)", len(patch))
	}
}

func TestGitPluginRequiresPrivateConfigAndCheckoutRoot(t *testing.T) {
	root := gitTestGrants(t, nil)
	gitTestContains(t, gitTestPage(t, root, "open", "").Text, "git-repos.json", "0600", "trusted local checkout")
	if err := root.WriteFile(gitConfigFile, []byte(`{"repo":"/tmp/repo"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := openGit(t.Context(), Host{Root: root}, Request{Op: "open"}); err == nil || !strings.Contains(err.Error(), "private regular file") {
		t.Fatalf("public configuration was not rejected: %v", err)
	}
	if err := root.Chmod(gitConfigFile, 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(gitConfigFile, []byte(`{"repo":"/tmp/a","repo":"/tmp/b"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openGit(t.Context(), Host{Root: root}, Request{Op: "open"}); err == nil || !strings.Contains(err.Error(), "unique") {
		t.Fatalf("duplicate grant was not rejected: %v", err)
	}

	repo, indirect := gitTestRepo(t), t.TempDir()
	gitTestWrite(t, indirect, ".git", "gitdir: "+filepath.Join(repo, ".git")+"\n")
	root = gitTestGrants(t, map[string]string{"repo": indirect})
	if _, err := openGit(t.Context(), Host{Root: root}, Request{Op: "branches", Key: "repo"}); err == nil || !strings.Contains(err.Error(), "own .git directory") {
		t.Fatalf("indirect checkout was not rejected: %v", err)
	}
}

func gitTestRepo(t *testing.T) string {
	t.Helper()
	if _, err := os.Stat("/usr/bin/git"); errors.Is(err, os.ErrNotExist) {
		t.Skip("system Git is unavailable")
	}
	repo := t.TempDir()
	gitTestExec(t, repo, "init", "-q", "-b", "main")
	gitTestWrite(t, repo, "tracked.txt", "base contents\n")
	gitTestExec(t, repo, "add", "tracked.txt")
	gitTestExec(t, repo, "commit", "-qm", "initial commit")
	return repo
}

func gitTestExec(t *testing.T, repo string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/usr/bin/git", append([]string{"-c", "user.name=TukTuk Test", "-c", "user.email=tuktuk@example.invalid"}, args...)...)
	cmd.Dir = repo
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func gitTestWrite(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func gitTestGrants(t *testing.T, grants map[string]string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	if grants != nil {
		data, err := json.Marshal(grants)
		if err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile(gitConfigFile, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func gitTestPage(t *testing.T, root *os.Root, op, key string) Page {
	t.Helper()
	p, err := openGit(t.Context(), Host{Root: root}, Request{Op: op, Key: key})
	if err != nil {
		t.Fatalf("%s: %v", op, err)
	}
	return p
}

func gitTestContains(t *testing.T, got string, fragments ...string) {
	t.Helper()
	for _, want := range fragments {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in %q", want, got[:min(len(got), 1000)])
		}
	}
}
