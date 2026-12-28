package tui

import (
	"sort"
	"strings"

	"tuktuk/internal/agent"
)

// An extra row is anchored after a count of model messages. Its payload is
// immutable once laid out, allowing the settled transcript to stay cached.
type transcriptEntry struct {
	after      int
	find       *findTurn
	call       *agent.Observation
	findStatus string
}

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
	transcriptLocal
)

var transcriptStyles = [...]string{"", "1;36", "1", "1;33", "1;36", "1", "1;2", "2", "36", "2;36", "1", "2", "1;36", "1;36"}

const streamingRole = "Assistant · streaming (not saved)"

type transcriptBlock struct {
	message string
	entry   transcriptEntry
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
	findHeading    int
	fittingWidth   int // accumulated while laying out one message
	partialWidth   int
	open           bool
	folded         bool
}

func (a *console) transcript() {
	c, t := &a.chat, &a.chatLayout
	n, room := max(43, a.width-5), a.room()
	priorRoom := a.chatRoom
	if priorRoom == 0 {
		priorRoom = room
	}
	follow := a.scroll >= max(0, len(t.rows)-priorRoom)
	common, entries := t.shared(c)
	total := len(c.messages) + len(c.entries)
	// Replacing a conversation goes to the latest response. On resize keep
	// a paused viewport in the same turn, even if earlier turns wrap more.
	nextIsMessage := entries == len(c.entries) || c.entries[entries].after+entries != common
	replaced := nextIsMessage && common < len(t.blocks) && common < total &&
		t.blocks[common].entry == (transcriptEntry{})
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
				for entries > 0 && c.entries[entries-1].after+entries-1 >= common {
					entries--
				}
				break
			}
		}
		t.width = n
	}
	if t.runID != c.runID {
		a.executionOpen = false
	}
	settledChanged := reflow || common != len(t.blocks) || common != total
	if settledChanged {
		message := common - entries
		if !reflow && common == len(t.blocks) && message < len(c.messages) && message%2 == 1 &&
			(entries == len(c.entries) || c.entries[entries].after != message) &&
			t.partial != "" && strings.HasPrefix(c.messages[message], t.partial) {
			start := t.blockStart(common)
			t.rows[start], t.styles[start] = "Assistant", transcriptAssistant
			fits := t.partialWidth
			if c.messages[message] == t.partial {
				t.trim(t.chatEnd)
			} else {
				fits = t.resume(c.messages[message])
			}
			t.blocks = append(t.blocks, transcriptBlock{message: c.messages[message], end: len(t.rows), fits: fits})
			common++
		} else {
			t.trim(t.blockStart(common))
			clear(t.blocks[common:])
			t.blocks = t.blocks[:common]
		}
		for i := common; i < total; i++ {
			if entries < len(c.entries) && i == c.entries[entries].after+entries {
				entry := c.entries[entries]
				var fits int
				if entry.find != nil {
					fits = t.localSearch(entry.find)
				} else if t.folded && entry.call != nil {
					t.add(fit("Tool · "+chatSafe(entry.call.Tool)+"   "+chatSafe(entry.call.Input), n), transcriptLocal)
					t.add("  Ctrl-O to show output", transcriptQuote)
				} else {
					fits = t.toolCall(entry)
				}
				t.blocks = append(t.blocks, transcriptBlock{entry: entry, end: len(t.rows), fits: fits})
				entries++
				continue
			}
			message := i - entries
			role, style := "You", transcriptUser
			if message%2 == 1 {
				role, style = "Assistant", transcriptAssistant
			}
			text := c.messages[message]
			fits := t.message(role, text, style)
			t.blocks = append(t.blocks, transcriptBlock{message: text, end: len(t.rows), fits: fits})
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
				t.add("[-] Execution   Ctrl-] close", transcriptExecution)
				t.wrap(chatSafe(t.runID), "    Run ID: ", "            ", transcriptBody, false, nil)
				t.add("    /inspect opens this run", transcriptBody)
			} else {
				t.add("[+] Execution   Ctrl-] details", transcriptExecution)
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

// Compare contiguous model-message spans without merging or copying chat data.
// In chats without extras this is just one prefix comparison.
func (t *transcriptLayout) shared(c *conversation) (blocks, entries int) {
	for i, entry := range c.entries {
		at := entry.after + i
		blocks += sharedMessages(t.blocks[blocks:], c.messages[blocks-i:entry.after])
		if blocks != at || at == len(t.blocks) || t.blocks[at].entry != entry {
			return blocks, i
		}
		blocks++
	}
	entries = len(c.entries)
	return blocks + sharedMessages(t.blocks[blocks:], c.messages[blocks-entries:]), entries
}

func sharedMessages(blocks []transcriptBlock, messages []string) int {
	i, end := 0, min(len(blocks), len(messages))
	for i < end && blocks[i].entry == (transcriptEntry{}) && blocks[i].message == messages[i] {
		i++
	}
	return i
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

func (a *console) foldToolOutput() {
	t := &a.chatLayout
	for i, entry := range a.chat.entries {
		if entry.call == nil {
			continue
		}
		t.folded = !t.folded
		a.notice = ""
		// The prefix preceding the first affected call is still valid.
		t.blocks = t.blocks[:entry.after+i]
		a.transcript()
		return
	}
	a.notice = "No tool output in this chat"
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
	case "\x1d": // Ctrl-]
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
