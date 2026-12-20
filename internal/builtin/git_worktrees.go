package builtin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

type gitTree struct {
	path, head, branch string
	locked             bool
}

func gitWorktreeParent(root *os.Root, id, repo string) (string, error) {
	if !gitRepoID.MatchString(id) {
		return "", ErrInvalid
	}
	parent, err := filepath.Abs(filepath.Join(root.Name(), "git-worktrees", id))
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil || resolved != parent || !gitReviewText(parent) || strings.ContainsAny(parent, "\n\t") || gitPathContains(repo, parent) || gitPathContains(parent, repo) {
		return "", errors.New("create the private git-worktrees/<repo ID> directory in TukTuk home, outside the approved checkout, with no symlinks")
	}
	for _, path := range []string{filepath.Dir(parent), parent} {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return "", errors.New("git-worktrees and its repository directory must be owner-only (0700)")
		}
	}
	return parent, nil
}

func gitPathContains(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func gitManagedTrees(ctx context.Context, repo, parent string, env []string) ([]gitTree, error) {
	out, err := gitExact(ctx, repo, env, nil, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var results []gitTree
	var tree gitTree
	for field := range strings.SplitSeq(out, "\x00") {
		key, value, _ := strings.Cut(field, " ")
		switch key {
		case "worktree":
			tree.path = value
		case "HEAD":
			tree.head = value
		case "branch":
			tree.branch = value
		case "locked", "prunable":
			tree.locked = true
		case "":
			if filepath.Dir(tree.path) == parent && gitRepoID.MatchString(filepath.Base(tree.path)) && gitOID.MatchString(tree.head) {
				results = append(results, tree)
			}
			tree = gitTree{}
		}
	}
	return results, nil
}

func gitWorktreesPage(ctx context.Context, root *os.Root, id, path string, env []string) (Page, error) {
	parent, err := gitWorktreeParent(root, id, path)
	if err != nil {
		return Page{}, err
	}
	trees, err := gitManagedTrees(ctx, path, parent, env)
	if err != nil {
		return Page{}, err
	}
	page := Page{
		Text: id + " · Managed worktrees\n" + parent + "\n\nNew worktrees are detached copies of the reviewed HEAD commit. The main checkout and index are not changed.",
		Actions: []Action{{Label: "Create isolated worktree", Op: "review-worktree", Key: id, Prompt: "Enter a new directory name (1–64 letters, digits, dots, underscores or hyphens, starting with a letter or digit)."}},
	}
	if len(trees) == 0 {
		page.Text += "\n\nNo managed worktrees."
	}
	for _, tree := range trees[:min(len(trees), 98)] {
		name := filepath.Base(tree.path)
		page.Text += "\n" + name + " · " + tree.head
		if !tree.locked && tree.branch == "" {
			page.Actions = append(page.Actions, Action{Label: "Review removal of " + name, Op: "review-remove-tree", Key: id + ":" + name})
		}
	}
	if len(trees) > 98 {
		page.Text += "\n[More worktrees omitted.]"
	}
	page.Actions = append(page.Actions, Action{Label: "Back to repository", Op: "repo", Key: id})
	return page, nil
}

func reviewGitWorktree(ctx context.Context, root *os.Root, r gitReview, name string) (Page, error) {
	if !gitRepoID.MatchString(name) {
		return Page{}, errors.New("enter a worktree name starting with a letter or digit, up to 64 letters, digits, dots, underscores or hyphens")
	}
	parent, err := gitWorktreeParent(root, r.id, r.grant.Path)
	if err != nil {
		return Page{}, err
	}
	r.name, r.worktree = name, filepath.Join(parent, name)
	if _, err := os.Lstat(r.worktree); !errors.Is(err, os.ErrNotExist) {
		return Page{}, errors.New("worktree destination already exists or cannot be inspected")
	}
	if err := gitWorktreeSize(ctx, r.grant.Path, gitEnvironment(), r.head); err != nil {
		return Page{}, err
	}
	return gitConfirm(root, r, "Create a detached worktree at:\n"+r.worktree+"\n\nCheckout: "+r.grant.Path+"\nCommit: "+r.head+"\n\nNo network or checkout hooks will run.", "Create this isolated local worktree?")
}

func reviewGitWorktreeRemoval(ctx context.Context, root *os.Root, r gitReview) (Page, error) {
	parent, err := gitWorktreeParent(root, r.id, r.grant.Path)
	if err != nil {
		return Page{}, err
	}
	r.worktree = filepath.Join(parent, r.name)
	r.head, r.worktreeIdentity, _, err = gitCleanWorktree(ctx, r.grant.Path, parent, r.worktree)
	if err != nil {
		return Page{}, err
	}
	return gitConfirm(root, r, "Remove the clean managed worktree at:\n"+r.worktree+"\n\nDetached commit: "+r.head+"\n\nThe commits and main checkout will be left alone. Do not place new files in this worktree during removal.", "Remove this clean, detached worktree?")
}

func gitWorktreeSize(ctx context.Context, repo string, env []string, head string) error {
	out, err := gitExact(ctx, repo, env, nil, "ls-tree", "-r", "-l", "-z", head)
	if err != nil {
		return err
	}
	var total int64
	for entry := range strings.SplitSeq(strings.TrimSuffix(out, "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		info, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(info)
		if !ok || len(fields) != 4 || fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") || strings.Count(name, "/") > 32 {
			return errors.New("managed worktrees require ordinary files with bounded paths; symlinks and submodules are not supported")
		}
		n, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil || n < 0 || n > 64<<20-total {
			return errors.New("reviewed worktree exceeds the 64 MiB checkout limit")
		}
		total += n
	}
	return nil
}

func gitWorktreeEnvironment(repo, target string) ([]string, os.FileInfo, error) {
	bad := errors.New("the managed worktree or its Git metadata is missing or was redirected")
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil || resolved != target {
		return nil, nil, bad
	}
	info, err := os.Lstat(target)
	if err != nil || !info.IsDir() {
		return nil, nil, bad
	}
	common := filepath.Join(repo, ".git")
	gitfile := filepath.Join(target, ".git")
	entry, err := gitWorktreePointer(gitfile)
	if err != nil || !strings.HasPrefix(entry, "gitdir: ") {
		return nil, nil, bad
	}
	meta := strings.TrimPrefix(entry, "gitdir: ")
	if filepath.Clean(meta) != meta || filepath.Dir(meta) != filepath.Join(common, "worktrees") {
		return nil, nil, bad
	}
	if resolved, err := filepath.EvalSymlinks(meta); err != nil || resolved != meta {
		return nil, nil, bad
	}
	back, err := gitWorktreePointer(filepath.Join(meta, "gitdir"))
	if err != nil || back != gitfile {
		return nil, nil, bad
	}
	rel, err := gitWorktreePointer(filepath.Join(meta, "commondir"))
	if err != nil || rel != "../.." {
		return nil, nil, bad
	}
	env := append(gitEnvironment(), "GIT_DIR="+meta, "GIT_COMMON_DIR="+common, "GIT_WORK_TREE="+target)
	return env, info, nil
}

func gitWorktreePointer(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return "", errors.New("invalid worktree pointer")
	}
	data, err := os.ReadFile(path)
	return strings.TrimSuffix(string(data), "\n"), err
}

func gitCleanWorktree(ctx context.Context, repo, parent, target string) (string, os.FileInfo, []string, error) {
	trees, err := gitManagedTrees(ctx, repo, parent, gitEnvironment())
	if err != nil {
		return "", nil, nil, err
	}
	i := slices.IndexFunc(trees, func(tree gitTree) bool { return tree.path == target })
	if i < 0 || trees[i].locked || trees[i].branch != "" {
		return "", nil, nil, errors.New("only registered, clean, unlocked, detached managed worktrees can be removed")
	}
	head := trees[i].head
	env, info, err := gitWorktreeEnvironment(repo, target)
	if err != nil {
		return "", nil, nil, err
	}
	if err := gitWorktreeSize(ctx, target, env, head); err != nil {
		return "", nil, nil, err
	}
	env, err = gitWithoutFilters(ctx, target, env)
	if err != nil {
		return "", nil, nil, err
	}
	flags, err := gitExact(ctx, target, env, nil, "ls-files", "-v", "-z")
	if err != nil {
		return "", nil, nil, err
	}
	for entry := range strings.SplitSeq(flags, "\x00") {
		if entry != "" && (entry[0] == 'S' || (entry[0] >= 'a' && entry[0] <= 'z')) {
			return "", nil, nil, errors.New("cannot verify all working files: the index has skip-worktree or assume-unchanged entries")
		}
	}
	status, err := gitExact(ctx, target, env, nil, "status", "--porcelain=v1", "--untracked-files=all", "--ignored", "--ignore-submodules=all", "--no-renames", "--")
	if err != nil {
		return "", nil, nil, err
	}
	if status != "" {
		return "", nil, nil, errors.New("worktree has staged, unstaged, untracked or ignored files; nothing was removed")
	}
	return head, info, env, nil
}

func applyGitWorktree(ctx context.Context, root *os.Root, r gitReview, env []string) (string, error) {
	repo := r.grant.Path
	parent, err := gitWorktreeParent(root, r.id, repo)
	if err != nil || filepath.Join(parent, r.name) != r.worktree {
		return "", errGitStale
	}
	meta := filepath.Join(repo, ".git")
	if _, err := os.Lstat(filepath.Join(meta, "commondir")); !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("managed worktrees require a checkout with its own common Git directory")
	}
	if info, err := os.Lstat(filepath.Join(meta, "worktrees")); !errors.Is(err, os.ErrNotExist) && (err != nil || !info.IsDir()) {
		return "", errors.New("Git worktree metadata must be a local directory without symlinks")
	}
	// Git starts its own built-in commands when managing worktrees. Give it
	// an exec path containing only the fixed Git binary, not the host PATH.
	helper, err := os.MkdirTemp(parent, ".tuktuk-git-")
	if err != nil {
		return "", errors.New("cannot prepare a private Git helper directory")
	}
	defer os.RemoveAll(helper)
	if err := os.Symlink(gitBinary, filepath.Join(helper, "git")); err != nil {
		return "", errors.New("cannot prepare the fixed Git helper")
	}
	// Child Git processes must follow their generated commondir rather than
	// inheriting the primary command's literal .git override.
	env = append(env, "GIT_EXEC_PATH="+helper)
	env = slices.DeleteFunc(env, func(item string) bool { return strings.HasPrefix(item, "GIT_COMMON_DIR=") })
	if r.op == "review-remove-tree" {
		head, info, treeEnv, err := gitCleanWorktree(ctx, repo, parent, r.worktree)
		if err != nil {
			return "", err
		}
		if head != r.head || !os.SameFile(info, r.worktreeIdentity) {
			return "", errGitStale
		}
		for _, item := range treeEnv {
			if strings.HasPrefix(item, "GIT_CONFIG_") && !strings.HasPrefix(item, "GIT_CONFIG_NOSYSTEM=") && !strings.HasPrefix(item, "GIT_CONFIG_GLOBAL=") {
				env = append(env, item)
			}
		}
		if _, err := gitExact(ctx, repo, env, nil, "worktree", "remove", "--", r.worktree); err != nil {
			return "", errors.New("could not confirm worktree removal; inspect the managed worktrees before retrying")
		}
		return "Removed clean managed worktree " + r.worktree + ".", nil
	}
	if _, err := os.Lstat(r.worktree); !errors.Is(err, os.ErrNotExist) {
		return "", errGitStale
	}
	if err := gitWorktreeSize(ctx, repo, env, r.head); err != nil {
		return "", err
	}
	if _, err := gitExact(ctx, repo, env, nil, "worktree", "add", "--detach", "--no-checkout", "--", r.worktree, r.head); err != nil {
		return "", errors.New("could not confirm worktree creation; inspect the managed worktrees before retrying")
	}
	// Scan the actual linked checkout's configuration before touching its
	// files; config includes can differ from those in the primary checkout.
	treeEnv, _, err := gitWorktreeEnvironment(repo, r.worktree)
	if err == nil {
		treeEnv, err = gitWithoutFilters(ctx, r.worktree, treeEnv)
	}
	if err == nil {
		_, err = gitExact(ctx, r.worktree, treeEnv, nil, "read-tree", "--reset", "-u", r.head)
	}
	if err != nil {
		return "", fmt.Errorf("worktree registered at %s but could not be populated; inspect it before retrying: %w", r.worktree, err)
	}
	return "Created detached worktree at " + r.worktree + " (" + r.head + "). The main checkout did not change.", nil
}
