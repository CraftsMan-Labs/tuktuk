package tui

import "fmt"

type chatMasthead struct {
	width        int
	model        destination
	textOnly     bool
	title, scope string
}

func (a *console) chatHeading(n int) (string, string) {
	c, h := &a.chat, &a.masthead
	d := c.target
	if h.width != n || h.model != d || h.textOnly != c.textOnly {
		h.width, h.model, h.textOnly = n, d, c.textOnly
		badge := "No model selected"
		h.scope = a.rule(n)
		if d.binding != "" {
			badge = printable(d.account) + " / " + printable(d.name)
			switch mode := billingMode(d.mode); {
			case d.mode == "":
				h.scope = "Read-only session / Ctrl-P choose model"
			case mode != "":
				action, short := "Enter sends chat history", "sends history"
				if !c.textOnly {
					action, short = "Enter reviews chat history", "reviews history"
				}
				switch {
				case len(mode)+3+len(action) <= n:
					h.scope = mode + " / " + action
				case len(mode)+3+len(short) <= n:
					h.scope = mode + " / " + short
				default:
					h.scope = action
				}
			default:
				h.scope = "Enter sends chat history"
			}
		}
		h.title = align("TUKTUK   /   Chat", fit(badge, n-19), n)
	}
	return h.title, h.scope
}

func (a *console) drawChat(set, setComposer func(int, string, string), setTranscript func(int, int), n int) {
	if a.layer == "picker" || a.pending.kind == "models" {
		a.drawModels(set, n)
		return
	}
	if a.layer == "sessions" || a.layer == "activity" {
		a.drawSessions(set, n)
		return
	}
	if a.layer != "" {
		a.drawChatOverlay(set, n)
		return
	}
	c := &a.chat
	title, scope := a.chatHeading(n)
	set(0, title, "1;36")
	set(1, scope, "2;36")
	a.chatViewport()
	height, room := a.composerHeight(), a.chatRoom
	statusRow := a.height - 3 - height
	if len(a.rows) == 0 {
		set(2, "What would you like to work on?", "1")
		if room > 1 && c.target.binding == "" {
			set(3, "/login    Continue with ChatGPT", "36")
			if room > 2 {
				set(4, "/model    Choose a configured model", "36")
			}
			if room > 3 {
				set(5, "/runs     Workflows and approvals", "36")
			}
			if room > 4 {
				set(6, "/provider Add an API provider", "36")
			}
			if room > 5 {
				set(7, "/plugins  Cards   /tools  Built-ins", "36")
			}
			if room > 6 {
				set(8, "/find     Find a folder or file by name", "36")
			}
		}
	} else {
		if t := &a.chatLayout; len(t.inline) != 0 && !a.plain && a.omtStyle.theme != "plain" && len(t.inlinePaint) != 2*a.height {
			t.inlinePaint = make([]transcriptPaint, 2*a.height)
		}
		for i := a.scroll; i < min(len(a.rows), a.scroll+room); i++ {
			setTranscript(i-a.scroll+2, i)
		}
	}

	hints := "Enter send   Ctrl-J newline   / commands"
	status := "^L model   ^R resume   ^T activity"
	if n >= 64 {
		status = "Ctrl-L model   Ctrl-R resume   Ctrl-T activity   /hotkeys"
	}
	toolMode := a.rule(n)
	switch {
	case c.target.binding == "":
		hints = "/ commands   /hotkeys   Ctrl-D quit"
	case c.toolsEnabled():
		toolMode = requestHints[c.maxRequests()]
		hints = "Enter review   Ctrl-J newline   / commands"
	case c.textOnly && c.target.mode != "":
		toolMode = "Text only / Ctrl-G for tools"
	}
	if c.target.binding != "" && c.target.mode == "" {
		hints = "Read-only   ^J newline  Alt-Up/Down history"
	}
	switch f := c.latestFind(); {
	case f != nil && f.state == findReview:
		status, hints = f.scopeHint(), "PgUp/PgDn scroll   Esc cancel"
		if f.bound != nil {
			hints = "PgUp/PgDn scroll   Esc decline"
			if f.target.Kind != "folder" {
				hints = "PgUp/PgDn  ^R refresh sharing  Esc decline"
			}
		}
		if a.scroll < a.maxScroll() {
			status = "PgDn to finish reviewing the search"
		}
		if a.notice != "" {
			status = a.notice
		}
		if a.pending.kind == "find-models" {
			status = "Checking file sharing for this model..."
		}
	case f != nil && (f.state == findChoices || f.state == findShareReview):
		status, hints = f.fileReviewHint(), "PgUp/PgDn   ^R rescan   Esc cancel run"
		if f.state == findShareReview {
			hints = "PgUp/PgDn   ^R rescan   Esc file choices"
		}
		if a.scroll < a.maxScroll() {
			status = "PgDn to finish review"
		}
		if a.notice != "" {
			status = a.notice
		}
	case f != nil && f.state == findScanning:
		status, hints = "Searching privately; model is paused...", "PgUp/PgDn scroll   Esc cancel run"
	case f != nil && f.state == findPreviewing:
		status, hints = "Reading preview privately; model is paused...", "PgUp/PgDn scroll   Esc cancel run"
	case f != nil && f.state == findSearching:
		status, hints = "Searching the server filesystem...", "PgUp/PgDn scroll   Esc abort"
		if f.bound != nil {
			status, hints = "Searching, then continuing with the model...", "PgUp/PgDn scroll   Esc cancel run"
			switch a.pending.findDecision.Scope {
			case "share":
				status = "Sharing, then continuing with the model..."
			case "private":
				status = "Keeping results private; continuing..."
			}
		}
	case f != nil && f.state == findDeclining:
		status, hints = "Declining and continuing with the model...", "PgUp/PgDn scroll   Esc cancel run"
	case a.busy():
		status, hints = a.chatBusyStatus(), "PgUp/PgDn transcript   Ctrl-C detach"
		if a.canDraft() {
			hints = "Draft the next prompt   Ctrl-C detach"
		}
	case a.notice != "":
		status = a.notice
	case a.scroll < a.maxScroll():
		status = "History paused   PgDn or Ctrl-End to latest"
	case c.recall != 0:
		status = "History   Alt-Up/Down to browse or restore"
	}

	if !a.busy() && !a.findActive() {
		if a.drawPathChoices(set, statusRow, room, n) {
			status, hints = "", "Up/Down move   Tab insert   Esc close"
		} else if cmds := c.commands(); len(cmds) != 0 {
			count := min(len(cmds), max(0, room-1), 4)
			first := max(0, c.slash-count+1)
			for i, cmd := range cmds[first : first+count] {
				prefix, style := "  ", ""
				if first+i == c.slash {
					prefix, style = "> ", "1;7;36"
				}
				set(statusRow-count+i, fmt.Sprintf("%s%-10s%s", prefix, cmd.name, cmd.hint), style)
			}
			if a.notice == "" {
				status = ""
			}
			hints = "Up/Down move   Tab fill   Enter run   Esc close"
		}
	}
	style := "2"
	if a.notice != "" || a.busy() || a.findActive() {
		style = "33"
	}
	set(statusRow, status, style)
	if a.findActive() {
		set(statusRow+1, a.rule(n), "2;36")
	} else {
		set(statusRow+1, toolMode, "2;36")
	}
	a.drawComposer(setComposer, statusRow+2, height)
	set(a.height-1, hints, "2")
}

func (a *console) chatBusyStatus() string {
	switch a.pending.kind {
	case "login", "logout":
		return "Reading account settings..."
	case "connect":
		return "Waiting for browser sign-in..."
	case "disconnect":
		return "Signing out..."
	case "runs":
		return "Opening run history..."
	case "page":
		return "Opening execution..."
	case "find-cancel":
		return "Canceling the run..."
	default:
		if a.chat.partial != "" {
			return "Receiving reply..."
		}
		return "Waiting for reply..."
	}
}

func (a *console) drawChatOverlay(set func(int, string, string), n int) {
	c := &a.chat
	title, badge := "TUKTUK   /   Models", "Details"
	status, hints := "Enter  Select this model", "Ctrl-R refresh   PgUp/PgDn scroll   Esc back"
	switch a.layer {
	case "session":
		title, badge = "TUKTUK   /   Session", "LOCAL"
		status, hints = "", "PgUp/PgDn scroll   Esc back"
	case "hotkeys":
		title, badge = "TUKTUK   /   Hotkeys", "CHAT"
		status, hints = "", "PgUp/PgDn scroll   Esc back"
	case "settings":
		title, badge = "TUKTUK   /   Settings", "THIS MODEL"
		status, hints = "Left/Right to change the request limit", "Enter save   Esc cancel"
	case "chat-consent":
		title, badge = "TUKTUK   /   Chat consent", "NOT SENT"
		hints = "PgDn review   Ctrl-S authorize   Esc cancel"
		status = "Type authorize: " + a.input + "_"
		a.caret, a.caretRow = 20+len(a.input), a.height-3
	case "setup":
		badge = "Setup"
		status, hints = "Enter ChatGPT   Ctrl-N API provider", "Ctrl-R refresh   PgUp/PgDn scroll   Esc back"
	case "login", "logout":
		title, badge = "TUKTUK   /   Accounts", fmt.Sprintf("%d / %d", c.choice+1, len(c.auth.Accounts))
		hints = "Esc cancel"
		if len(c.auth.Accounts) > 1 {
			hints = "Up/Down switch account   Esc cancel"
		}
		status = "Enter  Continue with ChatGPT"
		if a.layer == "logout" {
			status = "Enter  Sign out"
		}
	case "browser":
		title, badge = "TUKTUK   /   Sign in", "ChatGPT"
		status, hints = "", "u show link   PgDn scroll   Esc cancel"
	}
	set(0, align(title, fit(badge, n-19), n), "1;36")
	for i, s := range a.rows[a.scroll:min(len(a.rows), a.scroll+a.room())] {
		style := ""
		if i+a.scroll == 0 {
			style = "1;36"
		}
		set(i+2, s, style)
	}
	if a.busy() {
		status = a.chatBusyStatus()
	} else if a.scroll < a.maxScroll() {
		status = "PgDn  Review more"
		if a.layer == "chat-consent" {
			hints = "PgDn or End to finish review   Esc cancel"
			a.caret = 0
		}
	} else if a.notice != "" {
		status = a.notice
	}
	set(a.height-4, status, "33")
	set(a.height-3, a.rule(n), "2;36")
	set(a.height-1, hints, "2")
}
