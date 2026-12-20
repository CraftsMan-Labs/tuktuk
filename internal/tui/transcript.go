package tui

import (
	"sort"
	"strings"
)

const (
	transcriptBody uint8 = iota
	transcriptUser
	transcriptAssistant
	transcriptPending
	transcriptHeading
	transcriptSubheading
	transcriptMinorHeading
	transcriptQuote
	transcriptCode
	transcriptCodeLabel
	transcriptTableHead
	transcriptTableRule
	transcriptExecution
)

var transcriptStyles = [...]string{"", "1;36", "1", "1;33", "1;36", "1", "1;2", "2", "36", "2;36", "1", "2", "1;36"}

const streamingRole = "Assistant · streaming (not saved)"

type transcriptBlock struct {
	message string
	end     int
	fits    int // minimum reusable width; zero if wrapped or tabular
}

type transcriptLayout struct {
	width          int
	blocks         []transcriptBlock
	rows           []string
	styles         []uint8
	inline         []transcriptInline
	segments       []chatSpan
	inlineSerial   uint64
	inlinePaint    []transcriptPaint
	scratch        []chatSpan
	tableScratch   []chatSpan
	partial, runID string
	stream         chatMarkdown
	chatEnd        int
	fittingWidth   int // accumulated while laying out one message
	partialWidth   int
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
	// Replacing a conversation goes to the latest response. On resize keep
	// a paused viewport in the same turn, even if earlier turns wrap more.
	replaced := common < len(t.blocks) && common < len(c.messages)
	follow = follow || replaced
	reflow := t.width != n
	anchor, offset := -1, 0
	if reflow {
		if !follow {
			anchor = sort.Search(len(t.blocks), func(i int) bool { return t.blocks[i].end > a.scroll })
			offset = a.scroll - t.blockStart(anchor)
		}
		for i, block := range t.blocks[:common] {
			if block.fits == 0 || block.fits > n {
				common = i
				break
			}
		}
		t.width = n
	}
	if t.runID != c.runID {
		a.executionOpen = false
	}
	settledChanged := reflow || common != len(t.blocks) || common != len(c.messages)
	if settledChanged {
		if !reflow && common == len(t.blocks) && common < len(c.messages) &&
			t.partial != "" && common%2 == 1 && strings.HasPrefix(c.messages[common], t.partial) {
			start := t.blockStart(common)
			t.rows[start], t.styles[start] = "Assistant", transcriptAssistant
			fits := t.partialWidth
			if c.messages[common] == t.partial {
				t.trim(t.chatEnd)
			} else {
				fits = t.resume(c.messages[common])
			}
			t.blocks = append(t.blocks, transcriptBlock{c.messages[common], len(t.rows), fits})
			common++
		} else {
			t.trim(t.blockStart(common))
			clear(t.blocks[common:])
			t.blocks = t.blocks[:common]
		}
		for i := common; i < len(c.messages); i++ {
			role, style := "You", transcriptUser
			if i%2 == 1 {
				role, style = "Assistant", transcriptAssistant
			}
			fits := t.message(role, c.messages[i], style)
			t.blocks = append(t.blocks, transcriptBlock{c.messages[i], len(t.rows), fits})
		}
		t.chatEnd = len(t.rows)
		t.partial, t.stream = "", chatMarkdown{}
	}
	if settledChanged || t.partial != c.partial || t.runID != c.runID || t.open != a.executionOpen {
		switch {
		case t.partial == c.partial:
			t.trim(t.chatEnd)
		case t.partial != "" && strings.HasPrefix(c.partial, t.partial):
			t.partialWidth = t.resume(c.partial)
		default:
			t.trim(t.blockStart(len(t.blocks)))
			t.stream = chatMarkdown{}
			if c.partial != "" {
				t.add(streamingRole, transcriptPending)
				t.stream.row, t.stream.fits = len(t.rows), 1
				t.partialWidth = t.resume(c.partial)
			}
		}
		t.chatEnd = len(t.rows)
		t.partial, t.runID, t.open = c.partial, c.runID, a.executionOpen
		if t.runID != "" {
			if t.open {
				t.add("[-] Execution   Ctrl-G close", transcriptExecution)
				t.wrap(chatSafe(t.runID), "    Run ID: ", "            ", transcriptBody, false, nil)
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
			if anchor >= 0 {
				anchor = min(anchor, len(t.blocks))
				begin, end := t.blockStart(anchor), len(t.rows)
				if anchor < len(t.blocks) {
					end = t.blocks[anchor].end
				}
				a.scroll = begin + min(offset, max(0, end-begin-1))
			}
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

func (t *transcriptLayout) blockStart(i int) int {
	if i == 0 {
		return 0
	}
	return t.blocks[i-1].end
}

func (t *transcriptLayout) trim(end int) {
	clear(t.rows[end:])
	t.rows, t.styles = t.rows[:end], t.styles[:end]
	i := sort.Search(len(t.inline), func(i int) bool { return t.inline[i].row >= end })
	if i < len(t.inline) {
		t.segments = t.segments[:t.inline[i].first]
		t.inline = t.inline[:i]
	}
}

func (t *transcriptLayout) message(role, text string, style uint8) int {
	t.add(role, style)
	t.fittingWidth = 1
	state := chatMarkdown{}
	state.lines(t, text)
	state.preview(t, text)
	return t.finishWidth()
}

func (t *transcriptLayout) resume(text string) int {
	t.trim(t.stream.row)
	t.fittingWidth = t.stream.fits
	t.stream.lines(t, text)
	t.stream.row, t.stream.fits = len(t.rows), t.fittingWidth
	t.stream.preview(t, text)
	return t.finishWidth()
}

func (t *transcriptLayout) finishWidth() int {
	width := t.fittingWidth
	t.fittingWidth = 0
	return width
}
