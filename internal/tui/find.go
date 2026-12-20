package tui

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"tuktuk/internal/pathsearch"
)

type findRequest struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Scope string `json:"scope"`
}

type findState uint8

const (
	findReview findState = iota + 1
	findScanning
	findChoices
	findPreviewing
	findShareReview
	findSearching
	findDeclining
	findComplete
	findUnavailable
	findFailed
	findCanceled
	findLimit = 8
)

// Turns are immutable once given to the render cache.
type findTurn struct {
	bound               *findBinding
	request, output     string
	target              findRequest
	state               findState
	mode, path, outcome string
	scan                *findScanReply
	preview             *findPreviewReply
}

// Only an explicit, operator-entered /find command can use this parser.
func parseFindCommand(text string) (findRequest, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(text), "/find")
	args := strings.TrimLeftFunc(rest, unicode.IsSpace)
	if !ok || rest != "" && rest == args {
		return findRequest{}, false
	}
	if strings.ContainsAny(text, "\r\n") {
		return findRequest{}, true
	}
	first, name := args, ""
	if i := strings.IndexFunc(args, unicode.IsSpace); i >= 0 {
		first, name = args[:i], strings.TrimLeftFunc(args[i:], unicode.IsSpace)
	}
	switch first {
	case "folder", "file", "any":
		return findRequest{Kind: first, Name: findBasename(name)}, true
	default:
		return findRequest{Kind: "any", Name: findBasename(args)}, true
	}
}

func findBasename(name string) string {
	if len(name) >= 2 && name[0] == '"' && name[len(name)-1] == '"' {
		name = name[1 : len(name)-1]
	} else if strings.ContainsRune(name, '"') || strings.IndexFunc(name, unicode.IsSpace) >= 0 {
		return ""
	}
	if !(pathsearch.Query{Kind: "any", Name: name}).Valid() {
		return ""
	}
	return name
}

func (c *conversation) latestFind() *findTurn {
	if len(c.entries) != 0 {
		return c.entries[len(c.entries)-1].find
	}
	return nil
}

func (a *console) findActive() bool {
	f := a.chat.latestFind()
	return f != nil && f.state >= findReview && f.state <= findDeclining
}

func (a *console) openFind(target findRequest, request string) {
	a.openFindTurn(&findTurn{request: request, target: target, state: findReview})
}

func (a *console) openFindTurn(f *findTurn) {
	c := &a.chat
	count := 0
	for i := len(c.entries) - 1; i >= 0; i-- {
		if c.entries[i].find != nil {
			count++
			if count == findLimit {
				c.entries = slices.Delete(c.entries, i, i+1)
				break
			}
		}
	}
	c.entries = append(c.entries, transcriptEntry{after: len(c.messages), find: f})
	a.findScope, a.findScopeInvalid, a.notice = "", false, ""
	a.transcript()
	t := &a.chatLayout
	a.scroll = min(a.maxScroll(), t.blockStart(len(t.blocks)-1))
}

func (a *console) retryFind() {
	for i := len(a.chat.entries) - 1; i >= 0; i-- {
		if f := a.chat.entries[i].find; f != nil && f.state == findFailed && f.bound == nil {
			target := f.target
			target.Scope = ""
			a.openFind(target, "")
			return
		}
	}
}

func (a *console) setFind(f findTurn) {
	a.chat.entries[len(a.chat.entries)-1].find = &f
	a.findScope, a.findScopeInvalid, a.notice = "", false, ""
	a.transcript()
}

func (a *console) findKey(k key) {
	f := a.chat.latestFind()
	if k.name == "esc" {
		if f.bound != nil {
			switch f.state {
			case findReview:
				a.decideFind(*f, "reject", "")
			case findShareReview:
				next := *f
				next.state, next.path, next.preview = findChoices, "", nil
				a.showFindReview(next)
			default:
				a.cancelBoundFind(*f)
			}
			return
		}
		if f.state == findSearching {
			a.stopRequest()
		}
		next := *f
		next.state = findCanceled
		a.setFind(next)
		return
	}
	if a.chatScrollKey(k) {
		a.notice = ""
		return
	}
	switch k.name {
	case "up", "down", "home", "end":
		a.notice = ""
		a.move(k.name)
		return
	}
	if f.state == findChoices || f.state == findShareReview {
		a.fileReviewKey(*f, k)
		return
	}
	if f.state != findReview || a.busy() {
		return
	}
	switch k.name {
	case "\x12":
		if f.bound != nil && f.target.Kind != "folder" {
			a.findScope, a.findScopeInvalid, a.notice = "", false, ""
			a.load(query{kind: "find-models"})
		}
	case "paste", "oversize":
		a.findScope, a.findScopeInvalid = "", false
		a.notice = "Type the scope yourself; paste is disabled."
	case "backspace", "\x15":
		a.findScope, a.findScopeInvalid, a.notice = "", false, ""
	case "enter":
		if a.scroll < a.maxScroll() {
			a.notice = "Scroll to the end before confirming"
		} else if a.findScope != "home" && a.findScope != "machine" && !(f.bound != nil && a.findScope == "reject") {
			a.findScope, a.findScopeInvalid = "", false
			a.notice = f.scopeHint()
		} else if f.bound != nil {
			if a.findScope != "reject" && f.canReviewFiles() {
				a.scanFind(*f, a.findScope)
			} else {
				a.decideFind(*f, a.findScope, "")
			}
		} else {
			next := *f
			next.target.Scope, next.state = a.findScope, findSearching
			a.setFind(next)
			a.load(query{kind: "find", find: next.target})
		}
	default:
		if k.text == "" || a.findScopeInvalid {
			return
		}
		if a.scroll < a.maxScroll() {
			a.notice = "Scroll to the end before confirming"
			return
		}
		scope := a.findScope + k.text
		if k.name != k.text || len(k.text) != 1 ||
			(!strings.HasPrefix("home", scope) && !strings.HasPrefix("machine", scope) &&
				!(f.bound != nil && strings.HasPrefix("reject", scope))) {
			a.findScope, a.findScopeInvalid = "", true
			a.notice = f.scopeHint()
			return
		}
		a.findScope, a.notice = scope, ""
	}
}

func (f *findTurn) scopeHint() string {
	if f.bound != nil {
		return "Type home, machine or reject, then Enter"
	}
	return "Type home or machine, then Enter"
}

func (a *console) findResult(u update) {
	follow := a.scroll >= a.maxScroll()
	next := *a.chat.latestFind()
	next.state, next.output = findComplete, u.findText
	if u.err != nil {
		next.state, next.output = findFailed, u.err.Error()
	}
	a.setFind(next)
	if follow {
		a.scroll = min(a.maxScroll(), a.chatLayout.findHeading)
	}
}

func (t *transcriptLayout) localSearch(f *findTurn) int {
	t.fittingWidth = 1
	if f.request != "" {
		t.add("You", transcriptUser)
		t.wrap(chatSafe(f.request), "  ", "  ", transcriptBody, false, nil)
		t.add("", transcriptBody)
	}
	t.findHeading = len(t.rows)
	title := "Local search"
	if f.target.Scope != "" && f.target.Scope != "reject" {
		title += " (" + f.target.Scope + ")"
	}
	status, style := "", transcriptLocal
	switch f.state {
	case findReview:
		status, style = "Review required", transcriptPending
	case findScanning:
		status, style = "Searching privately…", transcriptPending
	case findChoices:
		status, style = "Select an exact file", transcriptPending
	case findPreviewing:
		status, style = "Preparing private preview…", transcriptPending
	case findShareReview:
		status, style = "Review file before sharing", transcriptPending
	case findSearching:
		status, style = "Searching…", transcriptPending
	case findDeclining:
		status, style = "Declining…", transcriptPending
	case findComplete:
		status = f.outcome
		if status == "" {
			status = "Complete"
		}
	case findUnavailable:
		status = "No private results returned"
	case findFailed:
		status, style = "Failed", transcriptPending
	case findCanceled:
		status = "Canceled"
		if f.target.Scope == "reject" {
			status = "Declined"
		}
	}
	t.wrap(title+" · "+status, "", "", style, true, nil)
	t.wrap("Kind: "+f.target.Kind+"   Name: "+chatSafe(strconv.Quote(f.target.Name)), "  ", "  ", transcriptBody, false, nil)
	switch f.state {
	case findReview:
		t.wrap("Home: search the server user's home directory.", "  ", "    ", transcriptBody, true, nil)
		t.wrap("Machine: search / except /proc /sys /dev /run.", "  ", "    ", transcriptBody, true, nil)
		t.wrap("Read-only; respects filesystem permissions.", "  ", "  ", transcriptBody, true, nil)
		if f.bound == nil {
			t.wrap("This request and its results stay out of model input.", "  ", "  ", transcriptBody, true, nil)
		} else {
			b := f.bound
			t.wrap(findPrivacyNotice(f.canReviewFiles()), "  ", "  ", transcriptBody, true, nil)
			t.wrap(fmt.Sprintf("Continues with up to %d remaining model request(s).", b.remaining), "  ", "  ", transcriptBody, true, nil)
			t.wrap(chatSafe(fmt.Sprintf("Run %s   Task %s   Review %d   Call %s", b.runID, b.taskID, b.seq, b.callID)), "  ", "  ", transcriptBody, true, nil)
		}
	case findChoices:
		t.fileChoices(f)
	case findShareReview:
		t.filePreview(f)
	case findSearching:
		if f.path != "" {
			t.wrap("File selected for sharing: "+chatSafe(strconv.Quote(f.path)), "  ", "    ", transcriptBody, true, nil)
		}
	case findComplete, findUnavailable:
		if f.path != "" {
			t.wrap("Approved file (path shown only here): "+chatSafe(strconv.Quote(f.path)), "  ", "    ", transcriptBody, true, nil)
		}
		if f.output != "" {
			if f.bound != nil {
				t.wrap("Search results (private)", "  ", "  ", transcriptBody, true, nil)
			}
			t.findLiteral(f.output)
		}
	case findFailed:
		t.wrap(chatSafe(f.output), "  ", "  ", transcriptBody, true, nil)
		if f.bound == nil {
			t.wrap("Ctrl-Y reviews the latest failed search again.", "  ", "  ", transcriptBody, true, nil)
		} else {
			t.wrap("Ctrl-O inspects the run. Do not resend an uncertain decision.", "  ", "  ", transcriptBody, true, nil)
		}
	}
	t.add("", transcriptBody)
	return t.finishWidth()
}

func (s api) findPaths(ctx context.Context, req findRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	res, err := s.openPath(ctx, "ui/find", []byte(encoded(req)), false, "")
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", errors.New("Path search timed out")
		}
		return "", err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		var reply struct {
			Text string `json:"text"`
		}
		reader := io.LimitedReader{R: res.Body, N: 64 << 10}
		if json.UnmarshalRead(&reader, &reply) != nil || reader.N == 0 || reply.Text == "" {
			return "", errors.New("Invalid path search reply")
		}
		return reply.Text, nil
	case http.StatusUnauthorized:
		return "", errors.New("Path search requires the server login code")
	case http.StatusForbidden:
		return "", errors.New("Path search is not allowed by server policy")
	case http.StatusTooManyRequests:
		return "", errors.New("A path search is already running on the server")
	default:
		return "", fmt.Errorf("Path search failed (HTTP %d)", res.StatusCode)
	}
}
