package tui

import "strings"

const (
	transcriptBody uint8 = iota
	transcriptUser
	transcriptAssistant
	transcriptPending
	transcriptHeading
	transcriptCode
	transcriptExecution
)

var transcriptStyles = [...]string{"", "1;36", "1;32", "1;33", "1", "36", "1;36"}

type transcriptBlock struct {
	message string
	end     int
}

type transcriptLayout struct {
	width          int
	blocks         []transcriptBlock
	rows           []string
	styles         []uint8
	partial, runID string
	open           bool
}

func (a *console) transcript() {
	c, t := &a.chat, &a.chatLayout
	n, room := max(43, a.width-5), a.room()
	priorRoom := a.chatRoom
	if priorRoom == 0 {
		priorRoom = room
	}
	follow := a.scroll >= max(0, len(t.rows)-priorRoom)
	common := 0
	for common < len(t.blocks) && common < len(c.messages) && t.blocks[common].message == c.messages[common] {
		common++
	}
	// Replacing the conversation (as opposed to appending another turn) starts
	// at its latest message. Resizing reflows without changing the draft.
	if common < len(t.blocks) && common < len(c.messages) {
		follow = true
	}
	reflow := t.width != n
	if reflow {
		common = 0
		t.width = n
	}
	if t.runID != c.runID {
		a.executionOpen = false
	}
	if reflow || common != len(t.blocks) || common != len(c.messages) ||
		t.partial != c.partial || t.runID != c.runID || t.open != a.executionOpen {
		end := 0
		if common > 0 {
			end = t.blocks[common-1].end
		}
		clear(t.rows[end:])
		clear(t.blocks[common:])
		t.rows, t.styles, t.blocks = t.rows[:end], t.styles[:end], t.blocks[:common]
		for i := common; i < len(c.messages); i++ {
			role, style := "You", transcriptUser
			if i%2 == 1 {
				role, style = "Assistant", transcriptAssistant
			}
			t.message(role, c.messages[i], style)
			t.blocks = append(t.blocks, transcriptBlock{c.messages[i], len(t.rows)})
		}
		t.partial, t.runID, t.open = c.partial, c.runID, a.executionOpen
		if t.partial != "" {
			t.message("Assistant  /  streaming (not saved)", t.partial, transcriptPending)
		}
		if t.runID != "" {
			if t.open {
				t.add("[-] Execution   Ctrl-G close", transcriptExecution)
				t.wrap(printable(t.runID), "    Run ID: ", "            ", transcriptBody, false)
				t.add("    Ctrl-O inspect this run", transcriptBody)
			} else {
				t.add("[+] Execution   Ctrl-G details", transcriptExecution)
			}
		}
	}
	a.rows, a.rowsAreChat = t.rows, true
	if a.layer == "" {
		a.chatRoom = room
		if follow {
			a.scroll = a.maxScroll()
		} else {
			a.scroll = min(a.scroll, a.maxScroll())
		}
	}
}

func (a *console) chatViewport() {
	room := a.room()
	if a.chatRoom != room {
		last := a.maxScroll()
		if a.scroll >= max(0, len(a.rows)-a.chatRoom) {
			a.scroll = last
		} else {
			a.scroll = min(last, a.scroll)
		}
		a.chatRoom = room
	}
}

func (a *console) chatScrollKey(k key) bool {
	if a.layer != "" {
		return false
	}
	a.chatViewport()
	switch k.name {
	case "pgup":
		a.scroll = max(0, a.scroll-a.room())
	case "pgdn":
		a.scroll = min(a.maxScroll(), a.scroll+a.room())
	case "wheel-up":
		a.scroll = max(0, a.scroll-3)
	case "wheel-down":
		a.scroll = min(a.maxScroll(), a.scroll+3)
	case "scroll-top":
		a.scroll = 0
	case "scroll-bottom":
		a.scroll = a.maxScroll()
	case "\x07": // Ctrl-G
		if a.chat.runID != "" {
			a.executionOpen = !a.executionOpen
			a.transcript()
			if a.executionOpen {
				a.scroll = a.maxScroll()
			}
		}
	default:
		return false
	}
	return true
}

func (t *transcriptLayout) add(s string, style uint8) {
	t.rows = append(t.rows, s)
	t.styles = append(t.styles, style)
}

func (t *transcriptLayout) message(role, text string, style uint8) {
	t.add(role, style)
	var fence byte
	var fenceLen int
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		trimmed := strings.TrimLeft(line, " ")
		if len(trimmed) >= 3 && len(line)-len(trimmed) <= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
			marker := trimmed[0]
			end := 1
			for end < len(trimmed) && trimmed[end] == marker {
				end++
			}
			if end >= 3 && fence == 0 {
				fence, fenceLen = marker, end
				title := "[code]"
				if lang := strings.TrimSpace(trimmed[end:]); lang != "" {
					title = "[code: " + printable(lang) + "]"
				}
				t.add(fit("  "+title, t.width), transcriptCode)
				continue
			}
			if marker == fence && end >= fenceLen && strings.TrimSpace(trimmed[end:]) == "" {
				fence = 0
				t.add("  [/code]", transcriptCode)
				continue
			}
		}
		if fence != 0 {
			t.wrap(printable(strings.ReplaceAll(line, "\t", "    ")), "  | ", "  | ", transcriptCode, false)
			continue
		}
		if line == "" {
			t.add("", transcriptBody)
			continue
		}
		if title := strings.TrimLeft(trimmed, "#"); len(title) != len(trimmed) && len(trimmed)-len(title) <= 6 && strings.HasPrefix(title, " ") {
			t.wrap(printable(strings.TrimSpace(title)), "  # ", "    ", transcriptHeading, true)
			continue
		}
		if quote, ok := strings.CutPrefix(trimmed, "> "); ok {
			t.wrap(printable(quote), "  > ", "  > ", transcriptBody, true)
			continue
		}
		if marker, body, ok := strings.Cut(trimmed, " "); ok && listMarker(marker) {
			indent := strings.Repeat(" ", min(8, len(line)-len(trimmed))+2)
			if marker == "*" || marker == "+" {
				marker = "-"
			}
			t.wrap(printable(body), indent+marker+" ", indent+strings.Repeat(" ", len(marker)+1), transcriptBody, true)
			continue
		}
		t.wrap(printable(line), "  ", "  ", transcriptBody, true)
	}
	t.add("", transcriptBody)
}

func listMarker(s string) bool {
	if s == "-" || s == "*" || s == "+" {
		return true
	}
	if len(s) < 2 || len(s) > 8 || s[len(s)-1] != '.' && s[len(s)-1] != ')' {
		return false
	}
	for i := range len(s) - 1 {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (t *transcriptLayout) wrap(s, prefix, rest string, style uint8, words bool) {
	for len(s) > t.width-len(prefix) {
		end := t.width - len(prefix)
		next := end
		if words {
			if i := strings.LastIndexByte(s[:end+1], ' '); i > 0 {
				end, next = i, i+1
			}
		}
		t.add(prefix+s[:end], style)
		s, prefix = s[next:], rest
	}
	t.add(prefix+s, style)
}
