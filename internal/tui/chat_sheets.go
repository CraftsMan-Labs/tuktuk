package tui

import (
	"fmt"
	"strings"

	"tuktuk/internal/agent"
	"tuktuk/internal/plan"
)

func (a *console) chatSheet() bool {
	return a.layer == "session" || a.layer == "hotkeys" || a.layer == "settings"
}

func (a *console) openChatSheet(name string) {
	a.overlay(name)
	switch name {
	case "settings":
		if a.chat.target.binding == "" || billingMode(a.chat.target.mode) == "" {
			a.openChat()
			a.notice = "Choose a model with /model first"
			return
		}
		a.chat.choice = a.chat.maxRequests()
		if a.chat.textOnly {
			a.chat.choice = 1
		}
		a.requestSettings()
	case "session":
		c := &a.chat
		a.lines = []string{"Conversation", fmt.Sprintf("%d turns   %d / %d bytes of encoded history", len(c.messages)/2, len(encoded(c.messages)), plan.MaxModelPromptBytes)}
		if c.runID != "" {
			a.lines = append(a.lines, "Run   "+c.runID+"   /inspect")
		}
		if c.target.binding == "" {
			a.lines = append(a.lines, "No model selected. Use /model.")
			break
		}
		a.lines = append(a.lines, "", c.target.account+" / "+c.target.name)
		if !c.toolsEnabled() {
			if c.target.mode == "" {
				a.lines = append(a.lines, "Read-only session")
			} else {
				a.lines = append(a.lines, "Text only   Ctrl-G to enable chat tools")
			}
			break
		}
		tools, stage := c.target.nativeTools()
		a.lines = append(a.lines, "Chat tools   "+strings.Join(tools, ", "))
		if stage != "" {
			a.lines = append(a.lines, "", "Staged files   "+stage)
			a.lines = append(a.lines, c.target.grant.Files...)
		}
	case "hotkeys":
		a.lines = []string{
			"Editor", "Shift-Enter / Ctrl-J   New line", "Alt-Up / Alt-Down      Prompt history",
			"Ctrl-A / Ctrl-E        Start / end of line", "Ctrl-W / Ctrl-U        Delete word / clear draft",
			"@ / Tab                Find / complete a staged path", "",
			"Chat", "Ctrl-L / Ctrl-P        Choose a model", "Ctrl-R                 Resume a chat",
			"Ctrl-G                 Toggle chat tools", "Ctrl-O                 Fold / unfold tool output",
			"Ctrl-]                 Execution details", "Ctrl-T                 Activity and approvals",
			"PgUp / PgDn            Scroll transcript", "Ctrl-Home / Ctrl-End   First / latest line",
			"Esc                    Close menu or review", "Ctrl-C / Ctrl-D        Exit TukTuk",
		}
	}
	a.rebuild()
}

func (a *console) chatSheetKey(k key) {
	if k.name == "esc" {
		a.input = ""
		a.openChat()
	} else if a.layer == "settings" {
		switch k.name {
		case "left", "down":
			a.chat.choice = max(1, a.chat.choice-1)
		case "right", "up":
			a.chat.choice = min(agent.MaxTurns, a.chat.choice+1)
		case "enter":
			a.chat.textOnly = a.chat.choice == 1
			if !a.chat.textOnly {
				a.chat.requestLimit = a.chat.choice
			}
			a.openChat()
			return
		default:
			a.move(k.name)
			return
		}
		a.requestSettings()
		a.rebuild()
	} else if k.name == "enter" || k.name == "q" {
		a.openChat()
	} else {
		a.move(k.name)
	}
}

func (c *conversation) maxRequests() int {
	if c.requestLimit != 0 {
		return c.requestLimit
	}
	return chatMaxTurns
}

var requestHints = func() [agent.MaxTurns + 1]string {
	var hints [agent.MaxTurns + 1]string
	for i := agent.MinTurns; i <= agent.MaxTurns; i++ {
		hints[i] = fmt.Sprintf("Tools / up to %d model requests / Ctrl-G", i)
	}
	return hints
}()

func (a *console) requestSettings() {
	n := a.chat.choice
	if n == 1 {
		a.lines = []string{"Text only   /   1 model request", "Enter sends history without tool review."}
		return
	}
	a.lines = []string{
		fmt.Sprintf("Tools   /   up to %d model requests", n),
		fmt.Sprintf("Tool calls: at most %d, then a text reply.", n-1),
		"More requests may cost more.",
		"Select 1 for text only.",
	}
}
