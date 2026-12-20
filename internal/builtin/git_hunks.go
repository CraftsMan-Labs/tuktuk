package builtin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const gitPatchLimit = 48 << 10

var (
	gitHunkHeader = regexp.MustCompile(`^@@ -[0-9]+(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@`)
	gitTextIndex  = regexp.MustCompile(`(?m)^index [0-9a-f]+\.\.[0-9a-f]+ 100(?:644|755)$`)
)

type gitHunk struct {
	file          int
	header, patch string
}

func gitHunkFingerprint(head, branch, diff string) string {
	h := sha256.New()
	io.WriteString(h, head)
	io.WriteString(h, "\x00")
	io.WriteString(h, branch)
	io.WriteString(h, "\x00")
	io.WriteString(h, diff)
	return hex.EncodeToString(h.Sum(nil))
}

func gitHunkDiff(ctx context.Context, r gitReview, env []string, commit bool) (string, error) {
	path := r.grant.Path
	// Do not bypass Git's in-progress operation state or create a commit that
	// leaves merge/rebase metadata behind.
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-apply", "rebase-merge", "sequencer"} {
		if _, err := os.Lstat(filepath.Join(path, ".git", name)); !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("finish or abort the in-progress Git operation outside TukTuk before staging or committing")
		}
	}
	conflicts, err := gitExact(ctx, path, env, nil, "ls-files", "--unmerged", "-z")
	if err != nil {
		return "", err
	}
	if conflicts != "" {
		return "", errors.New("resolve unmerged index entries outside TukTuk before staging or committing")
	}
	args := []string{"diff", "--patch", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-relative", "--ignore-submodules=all",
		"--src-prefix=a/", "--dst-prefix=b/", "--full-index", "--diff-algorithm=myers", "--no-indent-heuristic", "--unified=3", "--inter-hunk-context=0",
		"--output-indicator-new=+", "--output-indicator-old=-", "--output-indicator-context= "}
	if commit {
		args = append(args, "--cached", r.head)
	}
	diff, err := gitExact(ctx, path, env, nil, append(args, "--")...)
	if err != nil || commit || len(diff) > gitPatchLimit {
		return diff, err
	}
	return gitAddUntrackedDiffs(ctx, path, env, diff)
}

func gitAddUntrackedDiffs(ctx context.Context, path string, env []string, tracked string) (string, error) {
	untracked, err := gitExact(ctx, path, env, nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil || untracked == "" {
		return tracked, err
	}
	var diff strings.Builder
	diff.WriteString(tracked)
	n := 0
	for name := range strings.SplitSeq(strings.TrimSuffix(untracked, "\x00"), "\x00") {
		n++
		if n > 32 {
			return "", errors.New("too many untracked files to review at once; narrow the changes outside TukTuk")
		}
		target := filepath.Join(path, name)
		info, err := os.Lstat(target)
		if name == "-" || !filepath.IsLocal(name) || err != nil || !info.Mode().IsRegular() || info.Size() > gitPatchLimit {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(target); err != nil || resolved != target {
			continue
		}
		patch, err := gitExact(ctx, path, env, nil, "diff", "--no-index", "--patch", "--no-color", "--no-ext-diff", "--no-textconv",
			"--src-prefix=a/", "--dst-prefix=b/", "--full-index", "--", "/dev/null", name)
		if err != nil {
			return "", err
		}
		if diff.Len()+len(patch) > gitPatchLimit {
			return "", errors.New("too many Git changes to review at once; narrow the changes outside TukTuk")
		}
		diff.WriteString(patch)
	}
	return diff.String(), nil
}

func gitHunks(diff string) (hunks []gitHunk, skipped bool) {
	for file := 0; diff != ""; file++ {
		end := len(diff)
		if i := strings.Index(diff, "\ndiff --git "); i >= 0 {
			end = i + 1
		}
		section := diff[:end]
		diff = diff[end:]
		first := strings.Index(section, "\n@@ ")
		if first < 0 || !strings.HasPrefix(section, "diff --git ") || !gitReviewText(section) {
			skipped = true
			continue
		}
		header, patches := section[:first+1], section[first+1:]
		// Only ordinary text edits and regular text additions/deletions are
		// selectable. Never apply a mode, symlink, binary, or submodule change.
		oldMode, newMode := strings.Contains(header, "\nold mode "), strings.Contains(header, "\nnew mode ")
		regular := gitTextIndex.MatchString(header) && !oldMode && !newMode
		if !regular {
			for _, marker := range []string{"\nnew file mode 100644\n", "\nnew file mode 100755\n", "\ndeleted file mode 100644\n", "\ndeleted file mode 100755\n"} {
				regular = regular || strings.Contains(header, marker)
			}
			// Addition/deletion must be selected as a complete file.
			regular = regular && !strings.Contains(patches, "\n@@ ")
		}
		if !regular {
			skipped = true
			continue
		}
		for patches != "" {
			end := len(patches)
			if i := strings.Index(patches, "\n@@ "); i >= 0 {
				end = i + 1
			}
			hunks = append(hunks, gitHunk{file: file, header: header, patch: patches[:end]})
			patches = patches[end:]
		}
	}
	return hunks, skipped
}

func gitHunkAction(ctx context.Context, root *os.Root, review gitReview, env []string, expected, input string) (Page, error) {
	commit := review.op == "select-commit" || review.op == "review-commit"
	if commit && review.branch == "" {
		return Page{}, errors.New("committing requires a checked-out local branch; HEAD is detached")
	}
	env, err := gitWithoutFilters(ctx, review.grant.Path, env)
	if err != nil {
		return Page{}, err
	}
	diff, err := gitHunkDiff(ctx, review, env, commit)
	if err != nil {
		return Page{}, err
	}
	review.snapshot = gitHunkFingerprint(review.head, review.branch, diff)
	if expected != "" && expected != review.snapshot {
		return Page{}, errGitStale
	}
	hunks, skipped := gitHunks(diff)
	if len(diff) > gitPatchLimit || len(hunks) > 120 {
		return Page{}, errors.New("too many Git changes to review at once; narrow the changes outside TukTuk")
	}
	if expected == "" {
		return gitHunkSelectionPage(review, hunks, skipped, commit), nil
	}
	var selection struct {
		Hunks   []int  `json:"hunks"`
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(input), &selection, json.RejectUnknownMembers(true)) != nil || len(selection.Hunks) == 0 {
		return Page{}, errors.New(`enter a JSON object with the numbered hunks, e.g. {"hunks":[1,3]}`)
	}
	if commit {
		review.message = strings.TrimSpace(selection.Message)
		if review.message == "" || len(review.message) > 1024 || !gitReviewText(review.message) {
			return Page{}, errors.New("a commit message must contain 1–1,024 bytes of printable UTF-8 text")
		}
	} else if selection.Message != "" {
		return Page{}, ErrInvalid
	}
	review.patch, err = gitSelectedPatch(hunks, selection.Hunks)
	if err != nil {
		return Page{}, err
	}
	target := "Stage only this patch in " + review.id + " (" + review.grant.Path + ")."
	confirm := "Stage only these reviewed hunks?"
	if commit {
		identity := review.grant.Commit
		target = fmt.Sprintf("Commit only this patch to %s in %s (%s).\nParent: %s\nAuthor and committer: %s <%s>\nMessage:\n%s",
			review.branch, review.id, review.grant.Path, review.head, identity.Name, identity.Email, review.message)
		confirm = "Commit only these reviewed hunks, leaving all other staged and working changes alone?"
	}
	return gitConfirm(root, review, target+"\n\n"+review.patch, confirm)
}

func gitHunkSelectionPage(review gitReview, hunks []gitHunk, skipped, commit bool) Page {
	var text strings.Builder
	text.WriteString(review.id + " · Select unstaged hunks and new text files\n\n")
	label, op := "Review selected hunks for staging", "review-stage"
	prompt := `Enter the hunk numbers as JSON, e.g. {"hunks":[1,3]}.`
	if commit {
		text.Reset()
		text.WriteString(review.id + " · Select staged hunks to commit\n\n")
		label, op = "Review commit", "review-commit"
		prompt = `Enter hunk numbers and the commit message as JSON, e.g. {"hunks":[1,3],"message":"Fix the bug"}. Use \n for message line breaks.`
	}
	if skipped {
		text.WriteString("Skipped binary, mode-only, non-text, and other non-selectable changes.\n\n")
	}
	if len(hunks) == 0 {
		text.WriteString("No selectable text changes.")
	} else {
		last := -1
		for i, hunk := range hunks {
			if hunk.file != last {
				last = hunk.file
				text.WriteString(hunk.header)
			}
			fmt.Fprintf(&text, "[Hunk %d] %s", i+1, hunk.patch)
		}
	}
	page := Page{Text: text.String(), Actions: []Action{{Label: "Back to repository", Op: "repo", Key: review.id}}}
	if len(hunks) != 0 {
		page.Actions = append([]Action{{Label: label, Op: op, Key: review.id + ":" + review.snapshot, Prompt: prompt}}, page.Actions...)
	}
	return page
}

func gitSelectedPatch(hunks []gitHunk, selection []int) (string, error) {
	chosen := make([]bool, len(hunks))
	for _, n := range selection {
		if n < 1 || n > len(hunks) || chosen[n-1] {
			return "", errors.New("select each displayed hunk number at most once")
		}
		chosen[n-1] = true
	}
	var patch strings.Builder
	last, selectedFile, omittedDelta := -1, -1, 0
	for i, hunk := range hunks {
		if last != hunk.file {
			last, omittedDelta = hunk.file, 0
		}
		parts := gitHunkHeader.FindStringSubmatchIndex(hunk.patch)
		if parts == nil {
			return "", errors.New("unsupported Git hunk format")
		}
		count := func(group int) int {
			if parts[group*2] < 0 {
				return 1
			}
			n, _ := strconv.Atoi(hunk.patch[parts[group*2]:parts[group*2+1]])
			return n
		}
		if !chosen[i] {
			omittedDelta += count(3) - count(1)
			continue
		}
		if selectedFile != hunk.file {
			selectedFile = hunk.file
			patch.WriteString(hunk.header)
		}
		if omittedDelta == 0 {
			patch.WriteString(hunk.patch)
		} else {
			patch.WriteString(hunk.patch[:parts[4]])
			patch.WriteString(strconv.Itoa(count(2) - omittedDelta))
			patch.WriteString(hunk.patch[parts[5]:])
		}
	}
	return patch.String(), nil
}

func applyGitHunks(ctx context.Context, review gitReview, env []string) (string, error) {
	path := review.grant.Path
	meta := filepath.Join(path, ".git")
	index := filepath.Join(meta, "index")
	lock := index + ".lock"
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", errors.New("cannot lock the Git index; finish other Git operations and review again")
	}
	defer func() {
		if f != nil {
			f.Close()
			os.Remove(lock)
		}
	}()
	head, branch, err := gitHead(ctx, path, env)
	if err != nil || head != review.head || branch != review.branch {
		return "", errGitStale
	}
	env, err = gitWithoutFilters(ctx, path, env)
	if err != nil {
		return "", err
	}
	commit := review.op == "review-commit"
	diff, err := gitHunkDiff(ctx, review, env, commit)
	if err != nil {
		return "", err
	}
	if gitHunkFingerprint(head, branch, diff) != review.snapshot {
		return "", errGitStale
	}

	// An alternate index keeps review/apply failures away from the live index.
	// For a commit, build from HEAD and leave the live index entirely alone.
	dir, err := os.MkdirTemp(meta, "tuktuk-index-")
	if err != nil {
		return "", errors.New("cannot create a private temporary Git index")
	}
	defer os.RemoveAll(dir)
	temporary := filepath.Join(dir, "index")
	alt := append(env[:len(env):len(env)], "GIT_INDEX_FILE="+temporary)
	if commit {
		if _, err := gitExact(ctx, path, alt, nil, "read-tree", head); err != nil {
			return "", err
		}
	} else if err := gitCopyIndex(index, temporary); err != nil {
		return "", err
	}
	if _, err := gitExact(ctx, path, alt, strings.NewReader(review.patch), "apply", "--cached", "--whitespace=nowarn", "-"); err != nil {
		return "", errors.New("the reviewed patch could not be applied; the live index and branch were not changed")
	}
	if !commit {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err := f.Close(); err != nil {
			return "", errors.New("could not close the Git index lock")
		}
		// Publish while owning Git's standard lock. Never remove a different
		// writer's lock after releasing our own.
		if err := os.Rename(temporary, lock); err != nil {
			return "", errors.New("could not prepare the reviewed Git index")
		}
		if err := os.Rename(lock, index); err != nil {
			return "", errors.New("could not publish the reviewed Git index")
		}
		f = nil
		return "Staged only the reviewed hunks. The working files were not changed.", nil
	}
	tree, err := gitExact(ctx, path, alt, nil, "write-tree")
	tree = strings.TrimSpace(tree)
	if err != nil || !gitOID.MatchString(tree) {
		return "", errors.New("could not write the reviewed Git tree")
	}
	identity := review.grant.Commit
	alt = append(alt, "GIT_AUTHOR_NAME="+identity.Name, "GIT_AUTHOR_EMAIL="+identity.Email, "GIT_COMMITTER_NAME="+identity.Name, "GIT_COMMITTER_EMAIL="+identity.Email)
	object, err := gitExact(ctx, path, alt, strings.NewReader(review.message+"\n"), "commit-tree", tree, "-p", head, "--no-gpg-sign", "-F", "-")
	object = strings.TrimSpace(object)
	if err != nil || !gitOID.MatchString(object) {
		return "", errors.New("could not create the reviewed commit; the branch and index were not changed")
	}
	if _, err := gitExact(ctx, path, env, nil, "update-ref", "--no-deref", "-m", "TukTuk: commit reviewed hunks", branch, object, head); err != nil {
		return "", errors.New("could not confirm the branch update; inspect the current branch before retrying")
	}
	return "Created commit " + object + " on " + branch + ". Other staged hunks and working files were not changed.", nil
}

func gitCopyIndex(from, to string) error {
	const limit = 32 << 20
	info, err := os.Lstat(from)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return errors.New("Git index must be a regular local file no larger than 32 MiB")
	}
	source, err := os.Open(from)
	if err != nil {
		return errors.New("could not read the Git index")
	}
	defer source.Close()
	dest, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return errors.New("could not create a private copy of the Git index")
	}
	n, err := io.Copy(dest, io.LimitReader(source, limit+1))
	if closeErr := dest.Close(); err != nil || closeErr != nil || n > limit {
		return errors.New("could not copy the bounded Git index")
	}
	return nil
}
