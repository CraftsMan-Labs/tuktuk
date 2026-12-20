package tui

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"tuktuk/internal/pathsearch"
)

const sharedFindStatus = "File excerpt recorded for sharing"

type findReviewRequest struct {
	RunID  string `json:"runId"`
	TaskID string `json:"taskId"`
	Seq    int    `json:"seq"`
	Scope  string `json:"scope,omitempty"`
	Token  string `json:"token,omitempty"`
}

type findFileChoice struct {
	Path  string `json:"path"`
	Token string `json:"token"`
}

type findScanReply struct {
	Text   string           `json:"text"`
	Ticket string           `json:"ticket"`
	Mode   string           `json:"mode"`
	Files  []findFileChoice `json:"files"`
}

type findPreviewReply struct {
	Result string `json:"result"`
	Token  string `json:"token"`
}

func sharesFiles(mode string) bool { return mode == "ask" || mode == "selected" }

func findPrivacyNotice(reviewFiles bool) string {
	if reviewFiles {
		return "Match paths stay private. Sharing file text requires a separate decision."
	}
	return "Only you see matches; the model gets status only."
}

func (f *findTurn) canReviewFiles() bool {
	return f.target.Kind != "folder" && sharesFiles(f.mode)
}

func (a *console) recoveredFindModels(u update) {
	f := *a.chat.latestFind()
	f.mode = ""
	for _, account := range u.accounts {
		if account.Status == "ready" && account.LocalFind && account.Account == f.bound.account &&
			account.Binding == a.chat.target.binding && slices.Contains(account.Models, f.bound.name) {
			f.mode = account.FileSharing[f.bound.name]
			break
		}
	}
	a.chat.target.fileSharing = f.mode
	a.showFindReview(f)
	if u.err != nil {
		a.notice = "Cannot check sharing; only status can go to the model."
	}
}

func (a *console) showFindReview(f findTurn) {
	a.setFind(f)
	a.scroll = min(a.maxScroll(), a.chatLayout.findHeading)
}

func (a *console) scanFind(f findTurn, scope string) {
	f.target.Scope, f.state = scope, findScanning
	a.setFind(f)
	b := f.bound
	a.load(query{kind: "find-review", findReview: findReviewRequest{RunID: b.runID, TaskID: b.taskID, Seq: b.seq, Scope: scope}})
}

func (a *console) previewFind(f findTurn, file findFileChoice) {
	f.path, f.state = file.Path, findPreviewing
	a.setFind(f)
	b := f.bound
	a.load(query{kind: "find-review", findReview: findReviewRequest{RunID: b.runID, TaskID: b.taskID, Seq: b.seq, Token: file.Token}})
}

func (a *console) fileReviewResult(q query, u update) {
	f := *a.chat.latestFind()
	if q.findReview.Scope != "" {
		if u.err == nil && u.findScan.Mode != f.mode {
			u.err = errors.New("File sharing policy changed; refresh the run")
		}
		if u.err == nil {
			f.scan, f.output, f.state = u.findScan, u.findScan.Text, findChoices
		} else {
			f.target.Scope, f.state = "", findReview
		}
	} else if u.err != nil {
		f.path, f.state = "", findChoices
	} else {
		f.preview, f.state = u.findPreview, findShareReview
	}
	a.showFindReview(f)
	if u.err != nil {
		a.notice = u.err.Error()
	}
}

func (a *console) fileReviewKey(f findTurn, k key) {
	switch k.name {
	case "\x12": // Ctrl-R starts a new scope review, not a new scan.
		f.target.Scope, f.output, f.path = "", "", ""
		f.state, f.scan, f.preview = findReview, nil, nil
		a.showFindReview(f)
		return
	case "paste", "oversize":
		a.findScope, a.findScopeInvalid = "", false
		a.notice = "Type the decision yourself; paste is disabled."
		return
	case "backspace", "\x15":
		a.findScope, a.findScopeInvalid, a.notice = "", false, ""
		return
	}
	if a.scroll < a.maxScroll() {
		a.notice = "Scroll to the end before confirming"
		return
	}
	if k.name != "enter" {
		if k.text == "" || a.findScopeInvalid {
			return
		}
		c := k.text[0]
		if len(k.text) != 1 || k.name != k.text || len(a.findScope) == 16 || !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == ' ') {
			a.findScope, a.findScopeInvalid, a.notice = "", true, f.fileReviewHint()
			return
		}
		a.findScope, a.notice = a.findScope+k.text, ""
		return
	}
	if a.findScope == "private" {
		a.decideFind(f, "private", f.scan.Ticket)
		return
	}
	if f.state == findShareReview {
		if a.findScope == "share" {
			a.decideFind(f, "share", f.preview.Token)
			return
		}
	} else if text, ok := strings.CutPrefix(a.findScope, f.fileVerb()+" "); ok {
		n, err := strconv.Atoi(text)
		if err == nil && n > 0 && n <= len(f.scan.Files) && text == strconv.Itoa(n) {
			file := f.scan.Files[n-1]
			if f.mode == "ask" {
				a.previewFind(f, file)
			} else {
				f.path = file.Path
				a.decideFind(f, "share", file.Token)
			}
			return
		}
	}
	a.findScope, a.findScopeInvalid, a.notice = "", false, f.fileReviewHint()
}

func (f *findTurn) fileVerb() string {
	if f.mode == "ask" {
		return "preview"
	}
	return "share"
}

func (f *findTurn) fileReviewHint() string {
	switch {
	case f.state == findShareReview:
		return "Type share or private, then Enter"
	case len(f.scan.Files) == 0:
		return "Type private then Enter (no eligible files)"
	case f.mode == "ask":
		return "Type preview N or private, then Enter"
	default:
		return "Type share N or private, then Enter"
	}
}

func (t *transcriptLayout) findLiteral(text string) {
	for line := range strings.SplitSeq(text, "\n") {
		t.wrap(chatSafe(line), "  ", "  ", transcriptCode, false, nil)
	}
}

func (t *transcriptLayout) fileChoices(f *findTurn) {
	t.wrap("Search results (private)", "  ", "  ", transcriptBody, true, nil)
	t.findLiteral(f.output)
	if len(f.scan.Files) != 0 {
		t.wrap("Exact eligible files", "  ", "  ", transcriptBody, true, nil)
		for i, file := range f.scan.Files {
			t.wrap(fmt.Sprintf("%s %d: %s", f.fileVerb(), i+1, chatSafe(strconv.Quote(file.Path))), "  ", "    ", transcriptCode, false, nil)
		}
		if f.mode == "selected" {
			t.fileSharingWarning(f)
		}
	} else {
		t.wrap("No eligible file to share.", "  ", "  ", transcriptBody, true, nil)
	}
	t.wrap("private: continue without sharing file text.", "  ", "  ", transcriptBody, true, nil)
}

func (t *transcriptLayout) filePreview(f *findTurn) {
	t.wrap("Exact file: "+chatSafe(strconv.Quote(f.path)), "  ", "    ", transcriptBody, true, nil)
	t.fileSharingWarning(f)
	t.wrap("Exact bounded tool result", "  ", "  ", transcriptBody, true, nil)
	t.findLiteral(f.preview.Result)
}

func (t *transcriptLayout) fileSharingWarning(f *findTurn) {
	t.wrap("Share bounded file text with "+chatSafe(f.bound.account+" / "+f.bound.name)+".", "  ", "  ", transcriptBody, true, nil)
	t.wrap("The excerpt will be recorded in the journal. If policy inspection fails, sharing is blocked.", "  ", "  ", transcriptBody, true, nil)
	t.wrap("Search paths and other matches are not included. Private sends only status.", "  ", "  ", transcriptBody, true, nil)
}

func (s api) reviewFind(ctx context.Context, req findReviewRequest) (u update) {
	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	res, err := s.openPath(ctx, "ui/find/review", []byte(encoded(req)), false, "")
	if err != nil {
		u.err = err
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		u.err = fmt.Errorf("File review failed (HTTP %d)", res.StatusCode)
		return
	}
	reader := io.LimitedReader{R: res.Body, N: 512 << 10}
	if req.Scope != "" {
		var scan findScanReply
		if json.UnmarshalRead(&reader, &scan, json.RejectUnknownMembers(true)) == nil && reader.N != 0 &&
			scan.Ticket != "" && sharesFiles(scan.Mode) && !slices.ContainsFunc(scan.Files, func(f findFileChoice) bool {
			return f.Token == "" || !filepath.IsAbs(f.Path)
		}) {
			u.findScan = &scan
			return
		}
	} else {
		var preview findPreviewReply
		if json.UnmarshalRead(&reader, &preview, json.RejectUnknownMembers(true)) == nil && reader.N != 0 &&
			preview.Token != "" && pathsearch.ValidShared(preview.Result) {
			u.findPreview = &preview
			return
		}
	}
	u.err = errors.New("Invalid file review reply")
	return
}
