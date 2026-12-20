package builtin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeGitTestMutations(t *testing.T, root *os.Root, grants map[string]gitWriteGrant) {
	t.Helper()
	data, err := json.Marshal(grants)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(gitWriteConfig, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func gitTestAction(t *testing.T, root *os.Root, action Action, input string) Page {
	t.Helper()
	page, err := openGit(t.Context(), Host{Root: root}, Request{Op: action.Op, Key: action.Key, Input: input})
	if err != nil {
		t.Fatalf("%s: %v", action.Op, err)
	}
	return page
}

func gitTestOutput(t *testing.T, repo string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), gitBinary, args...)
	cmd.Dir = repo
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestGitReviewedHunksPreserveOtherIndexAndWorkingChanges(t *testing.T) {
	repo := gitTestRepo(t)
	root := gitTestGrants(t, map[string]string{"repo": repo})
	writeGitTestMutations(t, root, map[string]gitWriteGrant{"repo": {Path: repo, Stage: true, Commit: gitIdentity{Name: "Reviewer", Email: "reviewer@example.invalid"}}})
	var lines []string
	for i := range 30 {
		lines = append(lines, fmt.Sprintf("original line %02d\n", i))
	}
	base := strings.Join(lines, "")
	gitTestWrite(t, repo, "tracked.txt", base)
	gitTestWrite(t, repo, "separate.txt", "original separate\n")
	gitTestExec(t, repo, "add", "tracked.txt", "separate.txt")
	gitTestExec(t, repo, "commit", "-qm", "fixture")
	gitTestWrite(t, repo, "separate.txt", "unrelated staged\n")
	gitTestExec(t, repo, "add", "separate.txt")
	gitTestWrite(t, repo, "separate.txt", "unrelated unstaged\n")
	lines[0] = "not selected first\nextra inserted line\n"
	lines[29] = "selected last\n"
	working := strings.Join(lines, "")
	gitTestWrite(t, repo, "tracked.txt", working)
	gitTestWrite(t, repo, "new text.txt", "untracked text\n")

	stage := gitTestPage(t, root, "select-stage", "repo")
	gitTestContains(t, stage.Text, "[Hunk 2]", "selected last", "untracked text")
	// Hunk 1 belongs to separate.txt, hunk 2 to the first change in
	// tracked.txt, hunk 3 to its last change, and hunk 4 to the new file.
	review := gitTestAction(t, root, stage.Actions[0], `{"hunks":[3,4]}`)
	gitTestContains(t, review.Text, "selected last", "untracked text")
	if review.Actions[0].Confirm == "" || strings.Contains(review.Text, "not selected first") || strings.Contains(review.Text, "unrelated") {
		t.Fatalf("stage review was not exact: %s", review.Text)
	}
	gitTestAction(t, root, review.Actions[0], "")
	if _, err := openGit(t.Context(), Host{Root: root}, Request{Op: review.Actions[0].Op, Key: review.Actions[0].Key}); !errors.Is(err, errCheckoutReview) {
		t.Fatalf("stage approval replay: %v", err)
	}
	if index := gitTestOutput(t, repo, "show", ":tracked.txt"); index != strings.Replace(base, "original line 29\n", "selected last\n", 1) {
		t.Fatalf("incorrect contents in index: %q", index)
	}
	if got := gitTestOutput(t, repo, "show", ":new text.txt"); got != "untracked text\n" {
		t.Fatalf("new file did not stage: %q", got)
	}

	commit := gitTestPage(t, root, "select-commit", "repo")
	// Git orders staged files by path: new text, separate, tracked.
	review = gitTestAction(t, root, commit.Actions[0], `{"hunks":[3],"message":"Commit only reviewed text"}`)
	gitTestContains(t, review.Text, "Reviewer <reviewer@example.invalid>", "Commit only reviewed text", "selected last")
	gitTestAction(t, root, review.Actions[0], "")
	if got := gitTestOutput(t, repo, "show", "--format=%s", "--name-only", "HEAD"); got != "Commit only reviewed text\n\ntracked.txt\n" {
		t.Fatalf("unexpected selected commit: %q", got)
	}
	gitTestContains(t, gitTestOutput(t, repo, "diff", "--cached", "--name-only"), "new text.txt\n", "separate.txt\n")
	if got, err := os.ReadFile(filepath.Join(repo, "tracked.txt")); err != nil || string(got) != working {
		t.Fatalf("the original checkout changed: %v, %s", err, got)
	}
	if got, err := os.ReadFile(filepath.Join(repo, "separate.txt")); err != nil || string(got) != "unrelated unstaged\n" {
		t.Fatalf("unrelated working change was lost: %v, %s", err, got)
	}
}

func TestGitWriteGrantAndSnapshotGates(t *testing.T) {
	repo := gitTestRepo(t)
	root := gitTestGrants(t, map[string]string{"repo": repo})
	deny := func(req Request, want error) {
		t.Helper()
		if _, err := openGit(t.Context(), Host{Root: root}, req); !errors.Is(err, want) {
			t.Fatalf("%s: got %v, want %v", req.Op, err, want)
		}
	}
	deny(Request{Op: "select-stage", Key: "repo"}, errGitWrite)
	deny(Request{Op: "apply-git", Key: "repo"}, errCheckoutReview)
	grant := map[string]gitWriteGrant{"repo": {Path: repo, Stage: true}}
	writeGitTestMutations(t, root, grant)
	gitTestWrite(t, repo, "tracked.txt", "reviewed text\n")
	selectHunk := gitTestPage(t, root, "select-stage", "repo")
	review := gitTestAction(t, root, selectHunk.Actions[0], `{"hunks":[1]}`)
	gitTestWrite(t, repo, "tracked.txt", "changed after review\n")
	deny(Request{Op: review.Actions[0].Op, Key: review.Actions[0].Key}, errGitStale)
	if got := gitTestOutput(t, repo, "diff", "--cached"); got != "" {
		t.Fatalf("stale review changed index: %s", got)
	}
	selectHunk = gitTestPage(t, root, "select-stage", "repo")
	review = gitTestAction(t, root, selectHunk.Actions[0], `{"hunks":[1]}`)
	writeGitTestMutations(t, root, map[string]gitWriteGrant{"repo": {Path: t.TempDir(), Stage: true}})
	deny(Request{Op: review.Actions[0].Op, Key: review.Actions[0].Key}, errGitWrite)
	writeGitTestMutations(t, root, grant)
	gitTestWrite(t, repo, ".git/MERGE_HEAD", strings.TrimSpace(gitTestOutput(t, repo, "rev-parse", "HEAD"))+"\n")
	if _, err := openGit(t.Context(), Host{Root: root}, Request{Op: "select-stage", Key: "repo"}); err == nil || !strings.Contains(err.Error(), "in-progress") {
		t.Fatalf("merge state permitted staging: %v", err)
	}
}

func TestGitManagedWorktreeAndBranchReview(t *testing.T) {
	repo := gitTestRepo(t)
	root := gitTestGrants(t, map[string]string{"repo": repo})
	writeGitTestMutations(t, root, map[string]gitWriteGrant{"repo": {Path: repo, Branches: true, Worktrees: true}})
	if err := root.MkdirAll("git-worktrees/repo", 0700); err != nil {
		t.Fatal(err)
	}
	branch := gitTestAction(t, root, Action{Op: "review-branch", Key: "repo"}, "feature/one")
	if got := gitTestOutput(t, repo, "branch", "--list", "feature/one"); got != "" {
		t.Fatalf("review created branch: %s", got)
	}
	gitTestAction(t, root, branch.Actions[0], "")
	if got := gitTestOutput(t, repo, "branch", "--show-current"); got != "main\n" {
		t.Fatalf("main checkout switched branches: %s", got)
	}
	gitTestContains(t, gitTestOutput(t, repo, "branch", "--list", "feature/one"), "feature/one")
	gitTestWrite(t, repo, ".git/hooks/post-checkout", "#!/bin/sh\nprintf ran > \"$PWD\"/hook-ran\n")
	if err := os.Chmod(filepath.Join(repo, ".git", "hooks", "post-checkout"), 0700); err != nil {
		t.Fatal(err)
	}
	list := gitTestPage(t, root, "worktrees", "repo")
	create := gitTestAction(t, root, list.Actions[0], "feature-copy")
	const target = "git-worktrees/repo/feature-copy"
	if _, err := root.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree appeared before confirmation: %v", err)
	}
	gitTestAction(t, root, create.Actions[0], "")
	if got, err := root.ReadFile(target + "/tracked.txt"); err != nil || string(got) != "base contents\n" {
		t.Fatalf("isolated checkout not populated: %q %v", got, err)
	}
	if _, err := root.Stat(target + "/hook-ran"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree checkout executed a hook: %v", err)
	}
	list = gitTestPage(t, root, "worktrees", "repo")
	remove := gitTestAction(t, root, list.Actions[1], "")
	if err := root.WriteFile(target+"/untracked.txt", []byte("keep me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openGit(t.Context(), Host{Root: root}, Request{Op: remove.Actions[0].Op, Key: remove.Actions[0].Key}); err == nil || !strings.Contains(err.Error(), "untracked") {
		t.Fatalf("dirty worktree removal allowed: %v", err)
	}
	if got, err := root.ReadFile(target + "/untracked.txt"); err != nil || string(got) != "keep me\n" {
		t.Fatalf("dirty worktree was not preserved: %q %v", got, err)
	}
	if err := root.Remove(target + "/untracked.txt"); err != nil {
		t.Fatal(err)
	}
	remove = gitTestAction(t, root, list.Actions[1], "")
	gitTestAction(t, root, remove.Actions[0], "")
	if _, err := root.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("approved clean worktree still exists: %v", err)
	}
}
