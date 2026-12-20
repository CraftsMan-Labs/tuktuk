package builtin

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"tuktuk/internal/home"
)

const (
	gitConfigFile = "git-repos.json"
	gitBinary     = "/usr/bin/git"
	gitOutputMax  = 64 << 10
	gitRepoMax    = 100
	gitFilterMax  = 256
	gitDeadline   = 3 * time.Second

	gitSetup = `Configure Git access with a private git-repos.json file (mode 0600 or 0400) in TukTuk home, for example:

{"project":"/home/you/src/project"}

System Git 2.45 or newer must be installed at /usr/bin/git. Grant only trusted local checkout roots with a real .git directory. Trust the working tree, Git metadata, and any config includes, including while a read is in progress. Do not grant a repository controlled by someone else.`

	gitWriteSetup = `Local changes require a separate private git-writes.json file (mode 0600 or 0400). For example:

{"project":{"path":"/home/you/src/project","stage":true,"commit":{"name":"Your Name","email":"you@example.com"},"branches":true,"worktrees":true}}

Use the same repository ID and path as in git-repos.json. Each capability is optional. Worktrees require owner-only (0700) git-worktrees and git-worktrees/project directories under TukTuk home. Changes are individually reviewed; no remote commands are available.`
)

var gitPlugin = Plugin{
	ID:          "git",
	Title:       "Git",
	Permission:  "git:read",
	Description: "Inspect approved local repositories. Local changes require separate owner grants and review.",
	Open:        openGit,
	SetEnabled:  gitReviews.disable,
}

var gitRepoID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func openGit(ctx context.Context, h Host, req Request) (Page, error) {
	switch req.Op {
	case "select-stage", "select-commit", "review-stage", "review-commit", "review-branch",
		"worktrees", "review-worktree", "review-remove-tree", "apply-git":
		return gitWriteAction(ctx, h.Root, req)
	}
	if req.Input != "" || (req.Op == "open" && req.Key != "") {
		return Page{}, errors.New("unexpected Git input")
	}
	switch req.Op {
	case "open", "repo", "branches", "status", "staged", "unstaged":
	default:
		return Page{}, errors.New("unknown Git action")
	}

	repos, err := gitGrants(h.Root)
	if err != nil {
		return Page{}, err
	}
	if req.Op == "open" {
		if len(repos) == 0 {
			return Page{Text: gitSetup + "\n\n" + gitWriteSetup}, nil
		}
		ids := make([]string, 0, len(repos))
		for id := range repos {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		p := Page{Text: "Choose an approved local Git repository.\n\n" + gitWriteSetup, Actions: make([]Action, 0, len(ids))}
		for _, id := range ids {
			p.Actions = append(p.Actions, Action{Label: id, Op: "repo", Key: id})
		}
		return p, nil
	}

	path, allowed := repos[req.Key]
	if !allowed {
		return Page{}, errors.New("Git repository is not approved")
	}
	actions := []Action{
		{Label: "Branches", Op: "branches", Key: req.Key},
		{Label: "Changed files", Op: "status", Key: req.Key},
		{Label: "Staged diff", Op: "staged", Key: req.Key},
		{Label: "Unstaged diff", Op: "unstaged", Key: req.Key},
	}
	if req.Op == "repo" {
		text := req.Key + "\n\nExternal filters and diff drivers are disabled; filtered files may display their raw changes. Ordinary diff views omit untracked files and submodule changes."
		writes, err := gitWriteGrants(h.Root)
		if err != nil {
			text += "\n\n" + err.Error()
		} else if grant := writes[req.Key]; grant.Path == path {
			actions = append(actions, grant.actions(req.Key)...)
		}
		return Page{Text: text, Actions: actions}, nil
	}

	if _, err := gitCheckout(path); err != nil {
		return Page{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, gitDeadline)
	defer cancel()
	env := gitEnvironment()
	var title, empty string
	var args []string
	switch req.Op {
	case "branches":
		title, empty = "Branches (local and cached remote-tracking)", "No branches."
		args = []string{"for-each-ref", "--format=%(HEAD) %(refname:short)", "refs/heads/", "refs/remotes/"}
	case "status":
		title, empty = "Changed files", "No changed files."
		args = []string{"status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=all", "--no-renames", "--"}
	case "staged", "unstaged":
		args = []string{"diff", "--patch", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-relative", "--ignore-submodules=all", "--src-prefix=a/", "--dst-prefix=b/"}
		if req.Op == "staged" {
			title, empty = "Staged diff", "No staged changes."
			args = append(args, "--cached")
		} else {
			title, empty = "Unstaged diff", "No unstaged tracked changes."
		}
		args = append(args, "--")
	}
	if req.Op != "branches" {
		env, err = gitWithoutFilters(ctx, path, env)
		if err != nil {
			return Page{}, err
		}
	}
	data, limited, err := gitRun(ctx, path, env, args...)
	if err != nil {
		return Page{}, err
	}
	return Page{Text: gitPageText(req.Key+" · "+title, empty, data, limited), Actions: actions}, nil
}

// Do not let discovery, symlinks, or a .git pointer redirect commands.
func gitCheckout(path string) (os.FileInfo, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return nil, errors.New("approved Git checkout must exist at its configured path without symlinks")
	}
	info, err := os.Lstat(filepath.Join(path, ".git"))
	if err != nil || !info.IsDir() {
		return nil, errors.New("approved Git checkout must have its own .git directory; bare repositories and linked worktrees are not supported")
	}
	return info, nil
}

func gitGrants(root *os.Root) (map[string]string, error) {
	data, err := home.ReadPrivateConfig(root, gitConfigFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("cannot read git-repos.json; it must be a private regular file (mode 0600 or 0400)")
	}
	var repos map[string]string
	if json.Unmarshal(data, &repos) != nil || repos == nil || len(repos) > gitRepoMax {
		return nil, errors.New("git-repos.json must be a JSON object with at most 100 unique repository IDs mapped to absolute paths")
	}
	for id, path := range repos {
		if !gitRepoID.MatchString(id) || !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
			return nil, errors.New("git-repos.json requires IDs of 1–64 letters, digits, dots, underscores or hyphens starting with a letter or digit, and absolute paths")
		}
		repos[id] = filepath.Clean(path)
	}
	return repos, nil
}

func gitEnvironment() []string {
	// Do not inherit PATH, Git overrides, SSH agents, credentials, or proxy
	// settings. Invoke the system binary by absolute path instead.
	return []string{
		"PATH=/dev/null", "GIT_EXEC_PATH=/dev/null", "HOME=/dev/null", "XDG_CONFIG_HOME=/dev/null", "LC_ALL=C",
		"GIT_DIR=.git", "GIT_COMMON_DIR=.git", "GIT_WORK_TREE=.",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_ATTR_GLOBAL=/dev/null",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_ALLOW_PROTOCOL=", "GIT_PROTOCOL_FROM_USER=0", "GIT_TERMINAL_PROMPT=0",
	}
}

// --no-ext-diff and --no-textconv do not suppress clean/process filters. Find
// their keys (not values) in the same effective config Git will use and shadow
// them at command scope. The operator must trust the checkout and its config
// sources not to be replaced between this scan and the read.
func gitWithoutFilters(ctx context.Context, path string, env []string) ([]string, error) {
	data, limited, err := gitRun(ctx, path, env, "config", "--includes", "--null", "--name-only", "--get-regexp", `^filter\..*\.(clean|smudge|process|required)$`)
	if err != nil {
		return nil, err
	}
	if limited {
		return nil, errors.New("too many Git filter settings to disable safely")
	}
	seen := make(map[string]struct{})
	for key := range strings.SplitSeq(string(data), "\x00") {
		if key == "" {
			continue
		}
		if _, exists := seen[key]; exists {
			continue
		}
		if len(seen) == gitFilterMax {
			return nil, errors.New("too many Git filter settings to disable safely")
		}
		n := strconv.Itoa(len(seen))
		seen[key] = struct{}{}
		value := ""
		if strings.HasSuffix(key, ".required") {
			value = "false"
		}
		// -c key=value would split on an '=' in a subsection name.
		env = append(env, "GIT_CONFIG_KEY_"+n+"="+key, "GIT_CONFIG_VALUE_"+n+"="+value)
	}
	if len(seen) != 0 {
		env = append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(len(seen)))
	}
	return env, nil
}

func gitRun(ctx context.Context, path string, env []string, args ...string) ([]byte, bool, error) {
	return gitRunInput(ctx, path, env, nil, args...)
}

func gitRunInput(ctx context.Context, path string, env []string, input io.Reader, args ...string) ([]byte, bool, error) {
	fixed := []string{"--no-pager", "--no-optional-locks", "--no-lazy-fetch",
		"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null",
		"-c", "core.attributesFile=/dev/null", "-c", "core.excludesFile=/dev/null", "-c", "core.quotePath=true",
		"-c", "diff.autoRefreshIndex=false", "-c", "diff.orderFile=/dev/null", "-c", "submodule.recurse=false",
		"-c", "diff.suppressBlankEmpty=false", "-c", "apply.ignoreWhitespace=false", "-c", "core.splitIndex=false",
		"-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "i18n.commitEncoding=UTF-8",
		"-c", "worktree.useRelativePaths=false", "-c", "core.sparseCheckout=false",
		"-c", "protocol.allow=never",
	}
	cmd := exec.CommandContext(ctx, gitBinary, append(fixed, args...)...)
	cmd.Dir, cmd.Env = path, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 100 * time.Millisecond
	cmd.Stdin = input
	var stdout gitBoundedOutput
	cmd.Stdout = &stdout
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, false, errors.New("Git command canceled or timed out")
	}
	if stdout.limited {
		return stdout.buffer.Bytes(), true, nil
	}
	if err != nil {
		var exit *exec.ExitError
		// A config query without matches and a --no-index diff with changes
		// both use exit 1, but neither indicates a failed command.
		allowed := args[0] == "config" && stdout.buffer.Len() == 0 ||
			args[0] == "diff" && len(args) > 1 && args[1] == "--no-index"
		if !allowed || !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return nil, false, errors.New("Git could not complete the operation; verify /usr/bin/git is version 2.45 or newer and the repository and needed objects are available locally")
		}
	}
	return stdout.buffer.Bytes(), false, nil
}

var errGitOutputLimit = errors.New("Git output limit reached")

type gitBoundedOutput struct {
	buffer  bytes.Buffer
	limited bool
}

func (b *gitBoundedOutput) Write(p []byte) (int, error) {
	if remaining := gitOutputMax - b.buffer.Len(); len(p) > remaining {
		n, _ := b.buffer.Write(p[:remaining])
		b.limited = true
		return n, errGitOutputLimit
	}
	return b.buffer.Write(p)
}

func gitPageText(title, empty string, data []byte, limited bool) string {
	const note = "\n\n[Git output truncated.]"
	var text strings.Builder
	text.WriteString(title)
	text.WriteString("\n\n")
	if len(data) == 0 {
		text.WriteString(empty)
	}
	for _, r := range string(data) {
		if text.Len() > gitOutputMax-len(note)-4 {
			limited = true
			break
		}
		if r != '\n' && r != '\t' && !unicode.IsPrint(r) {
			r = '\uFFFD'
		}
		text.WriteRune(r)
	}
	if limited {
		text.WriteString(note)
	}
	return text.String()
}
