package builtin

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"tuktuk/internal/model"
	"tuktuk/internal/plan"
	"tuktuk/internal/workspace"
)

var filesPlugin = Plugin{
	ID:          "files",
	Title:       "File Explorer",
	Permission:  "files:read",
	Description: "Browse staged files, search with a search grant, and review edits with an edit grant. No checkout or model provider access.",
	Open:        openFiles,
	SetEnabled:  filesReviews.disable,
}

const (
	filesReadTool   = "read_file"
	filesSearchTool = "search"
	filesEditTool   = "edit_file"
	filesPageSize   = 99 // Reserve one action for the next workspace page.
)

var (
	errFilesRequest     = errors.New("invalid File Explorer action")
	errFilesUnavailable = errors.New("workspace or file is no longer approved or readable")
	errFilesConfig      = errors.New("check that models.json is valid, private, and owned by the current user (mode 0600 or 0400)")
)

type filesReview struct {
	scope    model.ExplorerWorkspace
	input    string
	proposal workspace.Proposal
}

var filesReviews checkoutReviews[filesReview]

func openFiles(ctx context.Context, host Host, req Request) (Page, error) {
	if req.Op != "search" && req.Op != "review-edit" && req.Input != "" {
		return Page{}, errFilesRequest
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	if req.Op == "apply-edit" {
		review, err := filesReviews.take(host.Root, req.Key)
		if err != nil {
			return Page{}, err
		}
		grant, err := model.ExplorerToolGrant(host.Root, review.scope, filesEditTool)
		if err != nil {
			return Page{}, filesModelError(err)
		}
		_, err = workspace.Apply(ctx, host.Root, grant, filesEditTool, review.input, review.proposal)
		if err != nil {
			return Page{}, fmt.Errorf("staged edit not applied: %w", err)
		}
		return Page{
			Text:    "Edited staged file " + review.scope.ID + "/" + review.proposal.Path + ". The checkout was not changed.",
			Actions: []Action{{Label: "Read updated file", Op: "read", Key: filesKey(review.scope, review.proposal.Path)}},
		}, nil
	}
	switch req.Op {
	case "open":
		if req.Key != "" {
			return Page{}, errFilesRequest
		}
		return listFilesWorkspaces(host.Root, 0)
	case "more":
		start, err := strconv.Atoi(req.Key)
		if err != nil || start <= 0 || start%filesPageSize != 0 {
			return Page{}, errFilesRequest
		}
		return listFilesWorkspaces(host.Root, start)
	case "browse", "read", "search", "review-edit":
		scope, path, ok := parseFilesKey(req.Key)
		if !ok || ((req.Op == "read" || req.Op == "review-edit") && path == "") || (req.Op == "search" && path != "") {
			return Page{}, errFilesRequest
		}
		if req.Op == "search" {
			grant, err := model.ExplorerToolGrant(host.Root, scope, filesSearchTool)
			if err != nil {
				return Page{}, filesModelError(err)
			}
			text, _, err := workspace.Prepare(ctx, host.Root, grant, filesSearchTool, req.Input)
			if err != nil {
				return Page{}, fmt.Errorf("search could not read the approved staged files: %w", err)
			}
			return Page{
				Text:    "Workspace " + scope.ID + " · Search results\n\n" + text,
				Actions: []Action{{Label: "Workspace files", Op: "browse", Key: filesKey(scope, "")}},
			}, nil
		}
		if req.Op == "review-edit" {
			return reviewFilesEdit(ctx, host.Root, scope, path, req.Input)
		}
		grant, err := model.ExplorerGrant(host.Root, scope)
		if err != nil {
			return Page{}, filesModelError(err)
		}
		if req.Op == "browse" {
			return browseFiles(ctx, host.Root, scope, grant, path)
		}
		text, _, err := workspace.Prepare(ctx, host.Root, grant, filesReadTool, path)
		if err != nil {
			if err := ctx.Err(); err != nil {
				return Page{}, err
			}
			return Page{}, errFilesUnavailable
		}
		if text == "" {
			text = "(Empty file)"
		}
		page := Page{Text: scope.ID + "/" + path + "\n\n" + text, Actions: []Action{parentFolder(scope, path)}}
		if _, err := model.ExplorerToolGrant(host.Root, scope, filesEditTool); err == nil {
			page.Actions = append(page.Actions, Action{
				Label: "Propose a staged edit", Op: "review-edit", Key: req.Key,
				Prompt: `Enter a JSON object like {"old":"old text","new":"replacement"}. The old text must occur exactly once. Use \n for line breaks. Review the replacement before applying it.`,
			})
		}
		return page, nil
	default:
		return Page{}, errFilesRequest
	}
}

func reviewFilesEdit(ctx context.Context, root *os.Root, scope model.ExplorerWorkspace, path, input string) (Page, error) {
	grant, err := model.ExplorerToolGrant(root, scope, filesEditTool)
	if err != nil {
		return Page{}, filesModelError(err)
	}
	var fields map[string]*string
	if len(input) > 512 || json.Unmarshal([]byte(input), &fields) != nil || len(fields) != 2 || fields["old"] == nil || fields["new"] == nil {
		return Page{}, errors.New(`enter a JSON object with two strings, "old" and "new" (up to 512 bytes including the selected path)`)
	}
	data, err := json.Marshal(map[string]string{"path": path, "old": *fields["old"], "new": *fields["new"]})
	if err != nil {
		return Page{}, errFilesRequest
	}
	edit := string(data)
	_, proposal, err := workspace.Prepare(ctx, root, grant, filesEditTool, edit)
	if err != nil {
		return Page{}, fmt.Errorf("cannot propose staged edit: %w", err)
	}
	key, err := filesReviews.remember(root, filesReview{scope: scope, input: edit, proposal: *proposal})
	if err != nil {
		return Page{}, err
	}
	return Page{
		Text: fmt.Sprintf("Review staged edit: %s/%s (%s / %s)\n\nBefore: %s\nAfter:  %s\n\nOnly the staged copy will be changed. The checkout will not be touched.",
			scope.ID, path, scope.Account, scope.Model, strconv.QuoteToASCII(proposal.Old), strconv.QuoteToASCII(proposal.New)),
		Actions: []Action{
			{Label: "Apply reviewed edit", Op: "apply-edit", Key: key, Confirm: "Apply this exact replacement to the approved staged copy?"},
			{Label: "Back to file", Op: "read", Key: filesKey(scope, path)},
		},
	}, nil
}

func listFilesWorkspaces(root *os.Root, start int) (Page, error) {
	entries, err := model.ExplorerWorkspaces(root)
	if err != nil {
		return Page{}, filesModelError(err)
	}
	if start >= len(entries) && start != 0 {
		return Page{}, errors.New("workspace list changed; reopen File Explorer")
	}
	if len(entries) == 0 {
		return Page{Text: "No approved readable workspaces.\n\n" +
			"In private models.json, add a workspaces entry to a local account for one of its models. Set id, exact relative files, and tools including read_file. " +
			"Stage copies in workspaces/<id> under the TukTuk home, using 0700 directories and 0600 or 0400 files. " +
			"Add search for literal search, or edit_file for reviewed edits to staged copies only. No running model service is needed."}, nil
	}
	end := min(start+filesPageSize, len(entries))
	page := Page{Text: "Choose an approved workspace. Each approval belongs to a local account and model.\n\n" +
		"Search requires search; editing requires edit_file and a separate confirmation for each replacement. Edits affect staged copies only."}
	for _, entry := range entries[start:end] {
		const separator = " — "
		label := entry.Account + " / " + entry.Model
		if len(label)+len(separator)+len(entry.ID) <= 240 {
			label += separator + entry.ID
		}
		page.Actions = append(page.Actions, Action{Label: label, Op: "browse", Key: filesKey(entry, "")})
	}
	if end < len(entries) {
		page.Actions = append(page.Actions, Action{Label: "More workspaces", Op: "more", Key: strconv.Itoa(end)})
	}
	return page, nil
}

func parentFolder(scope model.ExplorerWorkspace, path string) Action {
	dir := ""
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		dir = path[:i]
	}
	return Action{Label: "Up to " + scope.ID + "/" + dir, Op: "browse", Key: filesKey(scope, dir)}
}

func browseFiles(ctx context.Context, root *os.Root, scope model.ExplorerWorkspace, grant workspace.Grant, dir string) (Page, error) {
	prefix := ""
	page := Page{Text: "Workspace " + scope.ID + " (" + scope.Account + " / " + scope.Model + ")"}
	if dir != "" {
		prefix = dir + "/"
		page.Text += "\nDirectory: " + prefix
	}
	shownDirs := make(map[string]struct{})
	for _, approved := range grant.Files {
		relative, within := strings.CutPrefix(approved, prefix)
		if !within {
			continue
		}
		name, _, nested := strings.Cut(relative, "/")
		if _, shown := shownDirs[name]; nested && shown {
			continue
		}
		// Build the virtual tree from currently readable grant entries, never
		// by enumerating the staging directory or following symlinks.
		if _, _, err := workspace.Prepare(ctx, root, grant, filesReadTool, approved); err != nil {
			if err := ctx.Err(); err != nil {
				return Page{}, err
			}
			continue
		}
		op, label := "read", name
		if nested {
			shownDirs[name] = struct{}{}
			op, label = "browse", name+"/"
		}
		if len(label) > 240 {
			n := len(page.Actions) + 1
			page.Text += fmt.Sprintf("\n%d: %s", n, label)
			label = fmt.Sprintf("%d: %s…", n, label[:230])
		}
		page.Actions = append(page.Actions, Action{Label: label, Op: op, Key: filesKey(scope, prefix+name)})
	}
	if len(page.Actions) == 0 {
		if dir != "" {
			return Page{}, errFilesUnavailable
		}
		page.Text += "\n\nNo approved files are currently readable. Check that staged paths exist as private UTF-8 text files within the workspace size limit."
	}
	if dir != "" {
		page.Actions = append(page.Actions, parentFolder(scope, dir))
	}
	if dir == "" {
		if _, err := model.ExplorerToolGrant(root, scope, filesSearchTool); err == nil {
			page.Actions = append(page.Actions, Action{
				Label: "Search approved staged files", Op: "search", Key: filesKey(scope, ""),
				Prompt: "Enter the literal text to find in this workspace’s approved files (up to 512 bytes).",
			})
		}
	}
	return page, nil
}

// The component alphabets exclude '|', including model names that contain ':'
// or '/'. Include the workspace ID so a stale action cannot select a replacement.
func filesKey(entry model.ExplorerWorkspace, path string) string {
	return entry.Account + "|" + entry.Model + "|" + entry.ID + "|" + path
}

func parseFilesKey(key string) (model.ExplorerWorkspace, string, bool) {
	parts := strings.SplitN(key, "|", 4)
	if len(parts) != 4 || !plan.ValidID(parts[0]) || !plan.ValidModelName(parts[1]) || !plan.ValidID(parts[2]) ||
		(parts[3] != "" && !workspace.ValidInput(filesReadTool, parts[3])) {
		return model.ExplorerWorkspace{}, "", false
	}
	return model.ExplorerWorkspace{Account: parts[0], Model: parts[1], ID: parts[2]}, parts[3], true
}

func filesModelError(err error) error {
	if errors.Is(err, model.ErrConfig) {
		return errFilesConfig
	}
	return errFilesUnavailable
}
