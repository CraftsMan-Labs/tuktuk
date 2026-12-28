package tui

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"tuktuk/internal/engine"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
)

const workspacePageSize = 30

type workspaceBrowser struct {
	search                  string
	offset, index           int
	more, decisions, branch bool
	fork                    bool
	sessions                []engine.SessionSummary
	activity                []engine.Activity
}

func (s api) fetchWorkspace(ctx context.Context, q query, u *update) {
	if q.kind == "resume" {
		v := &u.session
		u.err = s.request(ctx, "sessions/"+q.id, nil, v)
		if u.err == nil && (v.ID != q.id || !plan.ValidID(v.Account) || !plan.ValidModelName(v.Model) || !model.ValidBinding(v.Binding) || len(v.Messages) == 0 || len(v.Messages)%2 != 0) {
			u.err = errors.New("invalid chat checkpoint")
		}
		return
	}
	// Superseded keystrokes should not each scan the local journal index.
	if q.search != "" && q.after == 0 {
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return
		}
	}
	path := fmt.Sprintf("%s?limit=%d&offset=%d&q=%s", q.kind, workspacePageSize, q.after, url.QueryEscape(q.search))
	if q.decisions {
		path += "&decisions=1"
	}
	if q.kind == "activity" {
		u.err = s.request(ctx, path, nil, &u.activity)
	} else {
		u.err = s.request(ctx, path, nil, &u.sessions)
	}
}

func (a *console) openWorkspace(layer string) {
	a.layer = layer
	a.browser = workspaceBrowser{}
	a.requestWorkspace(0)
}

func (a *console) requestWorkspace(offset int) {
	b := &a.browser
	b.index, b.offset, b.more = 0, offset, false
	b.sessions, b.activity = nil, nil
	a.notice = ""
	a.load(query{kind: a.layer, search: b.search, after: offset, decisions: b.decisions})
}

func (a *console) workspaceResult(q query, u update) {
	if u.err != nil {
		a.notice = u.err.Error()
		return
	}
	switch q.kind {
	case "sessions":
		a.browser.sessions, a.browser.more = u.sessions.Items, u.sessions.More
	case "activity":
		a.browser.activity, a.browser.more = u.activity.Items, u.activity.More
	case "resume":
		s := u.session
		d, ok := a.cachedDestination(s.Account, s.Model, s.Binding)
		if !ok {
			d = destination{account: s.Account, name: s.Model, binding: s.Binding}
		}
		c := &a.chat
		c.resetSession()
		c.setDestination(d)
		c.messages, c.runID = s.Messages, s.ID
		c.addToolCalls(s.ToolCalls, len(s.Messages)-1)
		a.openChat()
		if !ok {
			a.notice = "Read-only / Ctrl-P to select the original model"
		}
	}
}

func (a *console) inspectRun(id, taskID string) {
	a.history = false
	a.load(query{kind: "page", id: id, taskID: taskID})
}

func (a *console) branch() {
	if len(a.chat.messages) == 0 {
		a.notice = "Resume a conversation before branching"
		return
	}
	a.layer = "sessions"
	a.browser = workspaceBrowser{branch: true, index: len(a.chat.messages)/2 - 1}
}

func (a *console) workspaceCount() int {
	b := &a.browser
	if b.branch {
		return len(a.chat.messages) / 2
	}
	if a.layer == "activity" {
		return len(b.activity)
	}
	return len(b.sessions)
}

func (a *console) workspaceKey(k key) {
	b := &a.browser
	count := a.workspaceCount()
	if k.name == "esc" {
		a.stopRequest()
		a.openChat()
		return
	}
	if a.pending.kind == "resume" || a.pending.kind == "page" {
		return
	}
	switch k.name {
	case "up":
		b.index--
	case "down":
		b.index++
	case "home":
		b.index = 0
	case "end":
		b.index = count - 1
	case "pgdn":
		b.index += a.room()
	case "pgup":
		b.index -= a.room()
	case "left":
		if b.offset > 0 {
			a.requestWorkspace(b.offset - workspacePageSize)
		}
	case "right":
		if b.more {
			a.requestWorkspace(b.offset + workspacePageSize)
		}
	case "\t":
		if a.layer == "activity" {
			b.decisions = !b.decisions
			a.requestWorkspace(0)
		}
	case "\x12":
		if !b.branch {
			a.requestWorkspace(0)
		}
	case "enter":
		if count == 0 || a.busy() {
			return
		}
		if b.branch {
			c := &a.chat
			end := (b.index + 1) * 2
			if b.fork {
				end -= 2
				c.draft = c.messages[end]
				if strings.HasPrefix(strings.TrimSpace(c.draft), "/") {
					c.draft = strings.Replace(c.draft, "/", "//", 1)
				}
				c.cursor, c.draftSource = len(c.draft), c.target.modelKey()
			}
			prefix := c.messages[:end]
			entries := c.entries
			c.resetSession()
			c.messages = prefix[:len(prefix):len(prefix)]
			for _, entry := range entries {
				if entry.after >= len(prefix) {
					break
				}
				if entry.find == nil && entry.after%2 == 1 {
					c.entries = append(c.entries, entry)
				}
			}
			fork := b.fork
			a.openChat()
			a.notice = "Branch ready / next send creates a new run"
			if fork {
				a.notice = "Fork ready / edit the prompt before sending"
			}
		} else if a.layer == "activity" {
			v := b.activity[b.index]
			a.inspectRun(v.ID, v.TaskID)
		} else if a.chat.draft != "" {
			a.notice = "Finish or clear your draft before resuming"
		} else if id := b.sessions[b.index].ID; plan.ValidID(id) {
			a.load(query{kind: "resume", id: id})
		}
		return
	default:
		if b.branch {
			return
		}
		switch k.name {
		case "backspace":
			_, size := utf8.DecodeLastRuneInString(b.search)
			b.search = b.search[:len(b.search)-size]
		case "\x15":
			b.search = ""
		default:
			if k.text == "" || len(b.search)+len(k.text) > 256 || !utf8.ValidString(k.text) {
				return
			}
			b.search += k.text
		}
		a.requestWorkspace(0)
	}
	b.index = max(0, min(count-1, b.index))
}

func (a *console) drawSessions(set func(int, string, string), n int) {
	b := &a.browser
	count := a.workspaceCount()
	title, hints := "Sessions", "Enter resume   Esc back   Ctrl-R refresh"
	if b.branch {
		title, hints = "Branch after turn", "Enter branch   Esc back"
		if b.fork {
			title, hints = "Fork before turn", "Enter edit prompt   Esc back"
		}
	} else if a.layer == "activity" {
		title, hints = "Activity", "Enter inspect   Tab approvals   Esc back"
		if b.decisions {
			title, hints = "Needs review", "Enter inspect   Tab all tasks   Esc back"
		}
	}
	set(0, align("TUKTUK   /   "+title, fmt.Sprintf("Page %d", b.offset/workspacePageSize+1), n), "1;36")
	first := max(0, min(b.index-a.room()/2, count-a.room()))
	for i := first; i < min(first+a.room(), count); i++ {
		prefix, style := "  ", ""
		if i == b.index {
			prefix, style = "> ", "1;7;36"
		}
		var left, right string
		switch {
		case b.branch:
			left = fmt.Sprintf("%d  %s", i+1, printable(a.chat.messages[2*i]))
		case a.layer == "activity":
			t := b.activity[i]
			if t.Decision {
				left = "Review  "
			}
			left += t.PlanID + " / " + t.StepID
			right = t.Phase
		default:
			s := b.sessions[i]
			left = printable(s.Title)
			right = s.Created.Local().Format("Jan 02 15:04")
		}
		set(i-first+2, prefix+align(left, right, n-2), style)
	}
	status := a.notice
	if a.busy() {
		status = "Loading..."
	} else if status == "" && count == 0 {
		status = "No matches"
	} else if status == "" {
		switch {
		case b.branch:
			status = "Original history stays unchanged."
		case a.layer == "activity":
			status = "Run  " + b.activity[b.index].ID
		default:
			s := b.sessions[b.index]
			status = fmt.Sprintf("%s / %s   %d turns", s.Account, s.Model, s.Turns)
		}
	}
	set(a.height-4, status, "33")
	if b.more || b.offset > 0 {
		set(a.height-3, "Left / Right   Change page", "2")
	}
	if !b.branch {
		text := printable(b.search)
		if len(text) > n-10 {
			text = "..." + text[len(text)-(n-13):]
		}
		set(a.height-2, "Search > "+text, "36")
		a.caret = 12 + len(text)
	}
	set(a.height-1, hints, "2")
}
