package builtin

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"tuktuk/internal/home"
)

const gitWriteConfig = "git-writes.json"

var (
	gitReviews      checkoutReviews[gitReview]
	gitMutationSlot = make(chan struct{}, 1)
	gitOID          = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	gitBranchName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
	errGitWrite     = errors.New("this Git write requires a separate approval in private git-writes.json for the approved repository path")
	errGitStale     = errors.New("the repository or selected changes changed after review; review again")
)

type gitIdentity struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type gitWriteGrant struct {
	Path      string      `json:"path"`
	Stage     bool        `json:"stage"`
	Commit    gitIdentity `json:"commit"`
	Branches  bool        `json:"branches"`
	Worktrees bool        `json:"worktrees"`
}

func (g gitWriteGrant) actions(id string) (actions []Action) {
	if g.Stage {
		actions = append(actions, Action{Label: "Select unstaged hunks", Op: "select-stage", Key: id})
	}
	if g.Commit.Name != "" {
		actions = append(actions, Action{Label: "Compose a commit from staged hunks", Op: "select-commit", Key: id})
	}
	if g.Branches {
		actions = append(actions, Action{Label: "Create a local branch from HEAD", Op: "review-branch", Key: id, Prompt: "Enter a new local branch name. This does not switch the current checkout."})
	}
	if g.Worktrees {
		actions = append(actions, Action{Label: "Managed worktrees", Op: "worktrees", Key: id})
	}
	return actions
}

func (g gitWriteGrant) allows(op string) bool {
	switch op {
	case "select-stage", "review-stage":
		return g.Stage
	case "select-commit", "review-commit":
		return g.Commit.Name != ""
	case "review-branch":
		return g.Branches
	case "worktrees", "review-worktree", "review-remove-tree":
		return g.Worktrees
	default:
		return false
	}
}

func gitWriteGrants(root *os.Root) (map[string]gitWriteGrant, error) {
	data, err := home.ReadPrivateConfig(root, gitWriteConfig)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("cannot read private git-writes.json; Git changes are not enabled")
	}
	var grants map[string]gitWriteGrant
	if json.Unmarshal(data, &grants, json.RejectUnknownMembers(true)) != nil || grants == nil || len(grants) > gitRepoMax {
		return nil, errors.New("invalid git-writes.json; Git changes are not enabled")
	}
	for id, grant := range grants {
		if !gitRepoID.MatchString(id) || !filepath.IsAbs(grant.Path) || !gitReviewText(grant.Path) || strings.ContainsAny(grant.Path, "\n\t") || filepath.Clean(grant.Path) != grant.Path ||
			(grant.Commit != (gitIdentity{}) && (!gitIdentityField(grant.Commit.Name) || !gitIdentityField(grant.Commit.Email) || !strings.Contains(grant.Commit.Email, "@") || strings.ContainsRune(grant.Commit.Email, ' '))) {
			return nil, errors.New("git-writes.json requires canonical absolute repository paths and explicit valid commit identities")
		}
	}
	return grants, nil
}

func gitIdentityField(value string) bool {
	return value != "" && len(value) <= 160 && strings.TrimSpace(value) == value && gitReviewText(value) && !strings.ContainsAny(value, "<>,\n\t")
}

func gitReviewText(text string) bool {
	return utf8.ValidString(text) && strings.IndexFunc(text, func(r rune) bool {
		return r != '\n' && r != '\t' && !unicode.IsPrint(r)
	}) < 0
}

type gitReview struct {
	id, op           string
	grant            gitWriteGrant
	meta             os.FileInfo
	head, branch     string
	patch, snapshot  string
	message, name    string
	worktree         string
	worktreeIdentity os.FileInfo
}

func gitWriteAction(ctx context.Context, root *os.Root, req Request) (Page, error) {
	if len(req.Key) > 256 || len(req.Input) > 4096 {
		return Page{}, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if req.Op == "apply-git" {
		if req.Input != "" {
			return Page{}, ErrInvalid
		}
		review, err := gitReviews.take(root, req.Key)
		if err != nil {
			return Page{}, err
		}
		return applyGitReview(ctx, root, review)
	}
	id, extra, _ := strings.Cut(req.Key, ":")
	switch req.Op {
	case "select-stage", "select-commit", "worktrees":
		if req.Input != "" || id != req.Key {
			return Page{}, ErrInvalid
		}
	case "review-branch", "review-worktree":
		if id != req.Key {
			return Page{}, ErrInvalid
		}
	case "review-remove-tree":
		if req.Input != "" || !gitRepoID.MatchString(extra) {
			return Page{}, ErrInvalid
		}
	case "review-stage", "review-commit":
		if len(extra) != 64 || !gitOID.MatchString(extra) {
			return Page{}, ErrInvalid
		}
	}
	grant, meta, err := gitWritableCheckout(root, id, req.Op)
	if err != nil {
		return Page{}, err
	}
	env := gitEnvironment()
	if req.Op == "worktrees" {
		return gitWorktreesPage(ctx, root, id, grant.Path, env)
	}
	if req.Op == "review-remove-tree" {
		return reviewGitWorktreeRemoval(ctx, root, gitReview{id: id, op: req.Op, grant: grant, meta: meta, name: extra})
	}
	review := gitReview{id: id, op: req.Op, grant: grant, meta: meta}
	review.head, review.branch, err = gitHead(ctx, grant.Path, env)
	if err != nil {
		return Page{}, err
	}
	switch req.Op {
	case "select-stage", "select-commit", "review-stage", "review-commit":
		return gitHunkAction(ctx, root, review, env, extra, req.Input)
	case "review-branch":
		if !gitBranchName.MatchString(req.Input) || req.Input == "HEAD" {
			return Page{}, errors.New("enter a valid new branch name (letters, numbers, dots, underscores, slashes or hyphens)")
		}
		review.name = req.Input
		if _, err := gitExact(ctx, grant.Path, env, nil, "check-ref-format", "refs/heads/"+review.name); err != nil {
			return Page{}, errors.New("enter a valid Git branch name")
		}
		return gitConfirm(root, review, fmt.Sprintf("Create local branch %s in %s (%s) at %s.\n\nThe current checkout will not switch branches.", review.name, id, grant.Path, review.head), "Create this local branch?")
	case "review-worktree":
		return reviewGitWorktree(ctx, root, review, req.Input)
	}
	return Page{}, ErrInvalid
}

func gitWritableCheckout(root *os.Root, id, op string) (gitWriteGrant, os.FileInfo, error) {
	repos, err := gitGrants(root)
	if err != nil {
		return gitWriteGrant{}, nil, err
	}
	writes, err := gitWriteGrants(root)
	if err != nil {
		return gitWriteGrant{}, nil, err
	}
	grant := writes[id]
	if repos[id] == "" || grant.Path != repos[id] || !grant.allows(op) {
		return gitWriteGrant{}, nil, errGitWrite
	}
	meta, err := gitCheckout(grant.Path)
	return grant, meta, err
}

func gitExact(ctx context.Context, path string, env []string, input io.Reader, args ...string) (string, error) {
	out, limited, err := gitRunInput(ctx, path, env, input, args...)
	if err != nil {
		return "", err
	}
	if limited {
		return "", errors.New("Git output is too large to review; narrow the changes outside TukTuk")
	}
	return string(out), nil
}

func gitHead(ctx context.Context, path string, env []string) (head, branch string, err error) {
	out, err := gitExact(ctx, path, env, nil, "rev-parse", "--verify", "HEAD^{commit}")
	head = strings.TrimSuffix(out, "\n")
	if err != nil || !gitOID.MatchString(head) {
		return "", "", errors.New("Git changes require an existing local HEAD commit")
	}
	out, err = gitExact(ctx, path, env, nil, "rev-parse", "--symbolic-full-name", "HEAD")
	branch = strings.TrimSuffix(out, "\n")
	if err != nil {
		return "", "", err
	}
	if branch == "HEAD" {
		branch = ""
	} else if !strings.HasPrefix(branch, "refs/heads/") || !gitReviewText(branch) || strings.ContainsAny(branch, "\n\t") {
		return "", "", errors.New("cannot review this Git HEAD reference")
	}
	return head, branch, nil
}

func gitConfirm(root *os.Root, review gitReview, text, confirm string) (Page, error) {
	key, err := gitReviews.remember(root, review)
	if err != nil {
		return Page{}, err
	}
	return Page{Text: text, Actions: []Action{
		{Label: "Apply reviewed Git change", Op: "apply-git", Key: key, Confirm: confirm},
		{Label: "Back to repository", Op: "repo", Key: review.id},
	}}, nil
}

func applyGitReview(ctx context.Context, root *os.Root, review gitReview) (Page, error) {
	select {
	case gitMutationSlot <- struct{}{}:
		defer func() { <-gitMutationSlot }()
	case <-ctx.Done():
		return Page{}, ctx.Err()
	}
	grant, meta, err := gitWritableCheckout(root, review.id, review.op)
	if err != nil {
		return Page{}, err
	}
	if grant != review.grant || !os.SameFile(meta, review.meta) {
		return Page{}, errGitStale
	}
	path, env := grant.Path, gitEnvironment()
	if review.op != "review-remove-tree" {
		head, branch, err := gitHead(ctx, path, env)
		if err != nil || head != review.head || branch != review.branch {
			return Page{}, errGitStale
		}
	}
	var result string
	switch review.op {
	case "review-stage", "review-commit":
		result, err = applyGitHunks(ctx, review, env)
	case "review-branch":
		_, err = gitExact(ctx, path, env, nil, "update-ref", "--no-deref", "-m", "TukTuk: create reviewed branch", "refs/heads/"+review.name, review.head, strings.Repeat("0", len(review.head)))
		if err != nil {
			return Page{}, errors.New("could not confirm branch creation; inspect local branches before retrying")
		}
		result = "Created local branch " + review.name + " at " + review.head + ". The checkout did not switch branches."
	case "review-worktree", "review-remove-tree":
		result, err = applyGitWorktree(ctx, root, review, env)
	}
	if err != nil {
		return Page{}, err
	}
	return Page{Text: result, Actions: []Action{{Label: "Back to repository", Op: "repo", Key: review.id}}}, nil
}
