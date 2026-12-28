package tui

import (
	"strings"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
	"tuktuk/internal/workspace"
)

type destination struct {
	account, name, binding string
	mode, identity, url    string
	label, fileSharing     string
	localFind              bool
	grant                  *workspace.Grant
}

type conversation struct {
	target      destination
	draftSource modelKey
	composer
	catalog
	partial, runID string
	choice         int
	messages       []string
	entries        []transcriptEntry // Operator-only rows, never part of messages.
	textOnly       bool
	requestLimit   int
	callCount      int
	preview        *chatPreview
	draft          string
	cursor         int
	auth           model.LoginOptions
	link           string
	slash          int
}

func (a *console) openChat() {
	a.chat.preview = nil
	a.screen, a.layer, a.notice = "chat", "", ""
	a.filter = ""
	a.browser = workspaceBrowser{}
	a.chat.auth, a.chat.link, a.chat.slash = model.LoginOptions{}, "", 0
	a.transcript()
}

func (c *conversation) resetSession() {
	c.messages = nil
	c.entries = nil
	c.callCount = 0
	c.partial, c.runID = "", ""
	c.composer = composer{}
}

func (c *conversation) setDestination(d destination) {
	if c.target.modelKey() != d.modelKey() {
		c.textOnly = false
		c.requestLimit = 0
	}
	c.target = d
}

func (c *conversation) toolsEnabled() bool {
	return !c.textOnly && c.target.binding != "" && billingMode(c.target.mode) != ""
}

func (a *console) chatKey(k key) bool {
	if a.chatSheet() {
		a.chatSheetKey(k)
		return false
	}
	c := &a.chat
	if a.layer == "chat-consent" {
		p := c.preview
		quickSend := k.name == "\x13" && a.input == "" && a.scroll == a.maxScroll()
		if k.name == "esc" {
			a.input = ""
			a.scroll = p.scroll
			a.openChat()
		} else if quickSend || a.typedApproval(k, "authorize") {
			a.scroll = p.scroll
			a.openChat()
			a.submitChat(p)
		}
		return false
	}
	if a.layer == "provider" {
		a.providerKey(k)
		return false
	}
	if (a.layer == "picker" || a.layer == "setup") && k.name == "\x0e" && !a.busy() {
		a.openProvider()
		return false
	}
	if a.layer == "sessions" || a.layer == "activity" {
		a.workspaceKey(k)
		return false
	}
	if (a.layer == "setup" || a.layer == "model-info") && k.name == "\x12" && !a.busy() {
		a.refreshModels()
		return false
	}
	if a.layer == "model-info" && (k.name == "esc" || k.name == "\t") {
		a.layer = "picker"
		a.transcript()
		return false
	}
	if a.layer == "picker" && k.name != "esc" && !a.busy() {
		a.pickModel(k)
		return false
	}
	if a.layer == "" && !a.busy() && a.completePathKey(k) {
		return false
	}
	if a.layer == "" && k.name == "\x0f" && (!a.busy() || a.canDraft()) {
		a.foldToolOutput()
		return false
	}
	if a.layer == "" && a.chatScrollKey(k) {
		return false
	}
	switch k.name {
	case "pgup", "pgdn":
		a.move(k.name)
		return false
	case "esc":
		if a.pending.kind != "submit" && a.pending.kind != "disconnect" && a.pending.kind != "find-cancel" {
			if a.layer == "" && !a.busy() && len(c.commands()) != 0 {
				c.draft, c.cursor = "", 0
			}
			a.stopRequest()
			a.openChat()
		}
		return false
	}
	if a.layer == "browser" && k.name == "u" {
		a.loginLink()
		return false
	}
	if a.busy() {
		if a.pending.kind == "models" {
			a.editModelFilter(k)
		} else if a.canDraft() {
			a.composerKey(k)
		}
		return false
	}
	if a.layer == "login" || a.layer == "logout" {
		a.authKey(k.name)
		return false
	}
	if a.layer == "setup" || a.layer == "model-info" {
		if k.name == "enter" {
			if a.layer == "setup" {
				a.load(query{kind: "login"})
			} else if a.scroll < a.maxScroll() {
				a.move("pgdn")
			} else {
				a.selectModel()
			}
		} else if k.name == "up" || k.name == "down" || k.name == "home" || k.name == "end" {
			a.move(k.name)
		}
		return false
	}
	if matches := c.commands(); len(matches) > 0 {
		switch k.name {
		case "up", "down":
			c.slash = cycle(c.slash, len(matches), k.name)
			return false
		case "\t", "enter":
			c.draft = matches[c.slash].name
			if k.name == "\t" && c.draft == "/find" {
				c.draft += " "
			}
			c.cursor = len(c.draft)
			c.slash = 0
			if k.name == "\t" {
				return false
			}
		}
	}
	c.slash = 0
	switch k.name {
	case "enter":
		return a.sendChat()
	case "\x07":
		if c.target.binding == "" || billingMode(c.target.mode) == "" {
			a.notice = "Ctrl-P: choose a writable model to enable tools"
		} else {
			c.textOnly = !c.textOnly
			a.notice = ""
		}
		return false
	case "\x0c", "\x10":
		a.openModels()
	case "\x19":
		a.retryFind()
	case "\x12":
		a.openWorkspace("sessions")
	case "\x14":
		a.openWorkspace("activity")
	default:
		a.composerKey(k)
		return false
	}
	a.notice = ""
	return false
}

// Typing ahead never submits or authorizes another request.
func (a *console) canDraft() bool {
	return a.layer == "" && (a.pending.kind == "startup-models" ||
		a.pending.kind == "submit" && a.pending.command != nil &&
			(a.pending.command.verb == "chat" || a.pending.command.verb == "authorize"))
}

func (a *console) sendChat() bool {
	c := &a.chat
	text := strings.TrimSpace(c.draft)
	target, findCommand := parseFindCommand(c.draft)
	if findCommand && target.Name == "" {
		a.notice = "/find [folder|file|any] NAME; quote spaces"
		return false
	}
	if target.Name != "" {
		request := c.draft
		if c.recall != 0 {
			c.recallDraft(-c.recall)
		} else {
			c.replaceDraft(0, len(c.draft), "")
		}
		c.goal = 0
		a.openFind(target, request)
		return false
	}
	if rest, ok := strings.CutPrefix(text, "/omt"); ok && (rest == "" || strings.ContainsRune(" \t\r\n", rune(rest[0]))) {
		queryText := strings.TrimSpace(rest)
		if len(queryText) > 256 {
			a.notice = "Workspace search must be 256 bytes or fewer"
			return false
		}
		c.draft, c.cursor = "", 0
		a.openOMT(queryText)
		return false
	}
	if filter, ok := strings.CutPrefix(text, "/model "); ok {
		if len(filter) > 256 || strings.ContainsAny(filter, "\r\n") {
			a.notice = "Use one model filter up to 256 bytes"
			return false
		}
		a.openModels()
		a.editModelFilter(key{text: strings.ReplaceAll(filter, "/", " ")})
		c.draft, c.cursor, c.draftSource = "", 0, modelKey{}
		return false
	}
	if strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "//") {
		switch text {
		case "/quit", "/exit":
			return true
		case "/login", "/logout":
			a.load(query{kind: text[1:]})
		case "/runs":
			a.load(query{kind: "runs"})
		case "/new":
			c.resetSession()
			a.openChat()
		case "/model":
			a.openModels()
		case "/provider":
			a.openProvider()
		case "/hotkeys", "/session", "/settings":
			a.openChatSheet(text[1:])
		case "/inspect":
			if c.runID != "" {
				a.inspectRun(c.runID, "")
			} else {
				a.notice = "No run in this chat yet"
			}
		case "/plugins":
			a.openPlugins()
		case "/tools":
			a.openBuiltins()
		case "/resume":
			a.openWorkspace("sessions")
		case "/activity":
			a.openWorkspace("activity")
		case "/branch", "/fork":
			a.branch()
			a.browser.fork = text == "/fork"
		default:
			a.notice = "Type / for commands, // for a literal /"
			return false
		}
		c.draft, c.cursor = "", 0
		c.draftSource = modelKey{}
		return false
	}
	if text == "" {
		return false
	}
	if c.target.binding == "" {
		a.notice = "Ctrl-P to choose a model or sign in"
		return false
	}
	if c.draftSource.binding != "" && c.target.modelKey() != c.draftSource {
		a.notice = "This draft can only use its original model account. Choose it or clear the draft."
		return false
	}
	message := c.draft
	if strings.HasPrefix(text, "//") {
		message = strings.Replace(message, "//", "/", 1)
	}
	messages := append(c.messages, message)
	prompt := encoded(messages)
	if len(prompt) > plan.MaxModelPromptBytes {
		a.notice = "16 KiB limit. Shorten or Ctrl-U then /new"
		return false
	}
	if billingMode(c.target.mode) == "" {
		a.notice = "Resumed read-only. Ctrl-P: select the original model to continue."
		return false
	}
	p := &chatPreview{
		request:  engine.ChatRequest{CommandID: home.Token(16), Account: c.target.account, Model: c.target.name, Prompt: prompt},
		messages: messages, binding: c.target.binding,
	}
	if c.toolsEnabled() {
		p.request.Tools, p.workspace = c.target.nativeTools()
		p.request.MaxTurns = c.maxRequests()
		a.reviewChat(p)
	} else {
		a.submitChat(p)
	}
	return false
}

func (a *console) chatResult(q query, u update) {
	c := &a.chat
	switch q.kind {
	case "find":
		a.findResult(u)
		return
	case "find-review":
		a.fileReviewResult(q, u)
		return
	case "find-models":
		a.recoveredFindModels(u)
		return
	case "find-decision", "find-cancel":
		a.boundFindResult(q, u)
		return
	case "provider":
		a.providerResult(u.err)
		return
	case "sessions", "activity", "resume":
		a.workspaceResult(q, u)
		return
	case "login", "logout", "connect", "disconnect":
		a.authResult(q, u)
		return
	}
	if q.kind == "models" {
		if u.err != nil {
			a.notice = "Check models.json: " + u.err.Error()
			return
		}
		a.showModels(u.accounts)
		return
	}
	c.partial = ""
	if u.err != nil {
		a.failChat("Check /runs before retry: " + u.err.Error())
		return
	}
	if q.chat != nil {
		a.authorizeChat(q.chat, u.view)
		return
	}
	a.finishChat(u.view, 0)
}
