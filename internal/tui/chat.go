package tui

import (
	"strings"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
)

type destination struct {
	account, name, binding string
	mode, identity, url    string
	label                  string
}

type conversation struct {
	target      destination
	draftSource modelKey
	composer
	catalog
	partial, runID string
	choice         int
	messages       []string
	draft          string
	cursor         int
	auth           model.LoginOptions
	link           string
	slash          int
}

func (a *console) openChat() {
	a.screen, a.layer, a.notice = "chat", "", ""
	a.filter = ""
	a.browser = workspaceBrowser{}
	a.chat.auth, a.chat.link, a.chat.slash = model.LoginOptions{}, "", 0
	a.transcript()
}

func (c *conversation) resetSession() {
	c.messages = nil
	c.partial, c.runID = "", ""
	c.composer = composer{}
}

func (a *console) chatKey(k key) bool {
	c := &a.chat
	if a.layer == "find-review" || a.layer == "find-results" {
		a.findKey(k)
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
	if a.layer == "" && a.chatScrollKey(k) {
		return false
	}
	switch k.name {
	case "pgup", "pgdn":
		a.move(k.name)
		return false
	case "esc":
		if a.pending.kind != "submit" && a.pending.kind != "disconnect" {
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
	case "\x10":
		a.openModels()
	case "\x12":
		a.openWorkspace("sessions")
	case "\x14":
		a.openWorkspace("activity")
	case "\x0f":
		if c.runID != "" {
			a.inspectRun(c.runID, "")
		}
	default:
		a.composerKey(k)
		return false
	}
	a.notice = ""
	return false
}

func (a *console) sendChat() bool {
	c := &a.chat
	text := strings.TrimSpace(c.draft)
	target, findCommand := parseFindCommand(c.draft)
	if !findCommand {
		target = parseFindSentence(c.draft)
	} else if target.Name == "" {
		a.notice = "/find [folder|file|any] NAME; quote spaces"
		return false
	}
	if target.Name != "" {
		if c.recall != 0 {
			c.recallDraft(-c.recall)
		} else {
			c.replaceDraft(0, len(c.draft), "")
		}
		c.goal = 0
		a.openFind(target)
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
		case "/plugins":
			a.openPlugins()
		case "/tools":
			a.openBuiltins()
		case "/resume":
			a.openWorkspace("sessions")
		case "/activity":
			a.openWorkspace("activity")
		case "/branch":
			a.branch()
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
	// A destination-bound draft must not be recalled in a different chat.
	if c.draftSource.binding == "" {
		c.rememberDraft()
	}
	c.draftSource = modelKey{}
	c.runID = ""
	c.messages = messages
	c.draft, c.cursor = "", 0
	a.transcript()
	cmd := engine.ChatRequest{CommandID: home.Token(16), Account: c.target.account, Model: c.target.name, Prompt: prompt}
	a.load(query{kind: "submit", command: &action{"chat", "chat", cmd.CommandID, []byte(encoded(cmd))}})
	return false
}

func (a *console) chatResult(q query, u update) {
	c := &a.chat
	switch q.kind {
	case "find":
		a.findResult(u)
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
		a.notice = "Check /runs before retry: " + u.err.Error()
	} else if q.command.verb == "chat" {
		// The first POST only pins the workflow. Never grant the second POST
		// to a substituted prompt, agent, or previously attempted turn.
		v := u.view
		t := v.Tasks[0]
		c.runID = v.ID
		a.transcript()
		m := t.Model
		if len(v.Tasks) == 1 && v.PlanID == "chat" && t.ID == v.ID && t.Phase == "model" && m != nil &&
			m.Agent == nil && m.Binding == "" && m.Warning == "" && m.Account == c.target.account && m.Model == c.target.name && m.Prompt == encoded(c.messages) {
			cmd := engine.ModelRequest{TaskID: t.ID, Seq: m.Seq, Binding: c.target.binding, CommandID: home.Token(16)}
			a.load(query{kind: "submit", id: v.ID, command: &action{"authorize", "runs/" + v.ID + "/model", cmd.CommandID, []byte(encoded(cmd))}})
			return
		}
		a.notice = "Preview mismatch. Not sent. Check /runs."
	} else if t := u.view.Tasks[0]; u.view.Status == "completed" && t.Output != nil {
		c.messages = append(c.messages, *t.Output)
		a.notice = ""
		a.transcript()
		if target, _ := parseFindCommand(*t.Output); target.Name != "" {
			a.openFind(target)
		}
		return
	} else if t.Model != nil && t.Model.Warning != "" {
		a.notice = t.Model.Warning
	} else {
		a.notice = "No reply. Check /runs before retrying."
	}
	// Failed and uncertain attempts are never included in a later prompt.
	c.messages = c.messages[:len(c.messages)-1]
	a.transcript()
}
