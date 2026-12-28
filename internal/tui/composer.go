package tui

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"tuktuk/internal/plan"
)

const historyLimit = 32

type composer struct {
	history []string
	recall  int // 0 means the current, unsent draft.
	saved   string
	savedAt int
	goal    int // Preferred column plus one for consecutive Up/Down moves.
	paths   pathPicker
}

func (c *conversation) rememberDraft() {
	if n := len(c.history); n == 0 || c.history[n-1] != c.draft {
		if n == historyLimit {
			copy(c.history, c.history[1:])
			c.history = c.history[:n-1]
		}
		c.history = append(c.history, c.draft)
	}
	c.recall, c.saved, c.savedAt, c.goal = 0, "", 0, 0
}

func (c *conversation) recallDraft(step int) {
	next := min(len(c.history), max(0, c.recall+step))
	if next == c.recall {
		return
	}
	if c.recall == 0 {
		c.saved, c.savedAt = c.draft, c.cursor
	}
	c.recall = next
	if next == 0 {
		c.draft, c.cursor = c.saved, c.savedAt
		c.saved, c.savedAt = "", 0
	} else {
		c.draft = c.history[len(c.history)-next]
		c.cursor = len(c.draft)
	}
}

func (a *console) composerKey(k key) bool {
	c := &a.chat
	at, insert := c.cursor, k.text
	if k.name != "up" && k.name != "down" {
		c.goal = 0
	}
	switch k.name {
	case "up", "down":
		step := -1
		if k.name == "down" {
			step = 1
		}
		lines := a.draftLines(a.width - 7)
		i := caretLine(lines, at)
		if len(lines) == 1 {
			c.recallDraft(-step)
		} else if next := i + step; next >= 0 && next < len(lines) {
			if c.goal == 0 {
				c.goal = lines[i].column(c.draft, at) + 1
			}
			line := lines[next]
			end := line.end
			if next+1 < len(lines) && lines[next+1].start == end {
				// At a soft wrap the shared boundary belongs to the next row.
				end = line.last
			}
			c.cursor = line.start + draftOffset(c.draft[line.start:end], c.goal-1)
		}
	case "history-up":
		c.recallDraft(1)
	case "history-down":
		c.recallDraft(-1)
	case "left":
		c.cursor = a.draftLeft(at)
	case "right":
		size, _ := nextChatCell(c.draft[at:])
		c.cursor += size
	case "word-left":
		c.cursor = wordLeft(c.draft[:at])
	case "word-right":
		c.cursor += wordRight(c.draft[at:])
	case "home", "\x01":
		c.cursor = strings.LastIndexByte(c.draft[:at], '\n') + 1
	case "end", "\x05":
		if i := strings.IndexByte(c.draft[at:], '\n'); i >= 0 {
			c.cursor += i
		} else {
			c.cursor = len(c.draft)
		}
	case "backspace":
		c.replaceDraft(a.draftLeft(at), at, "")
	case "delete":
		size, _ := nextChatCell(c.draft[at:])
		c.replaceDraft(at, at+size, "")
	case "\x17": // Ctrl-W
		c.replaceDraft(wordLeft(c.draft[:at]), at, "")
	case "\x15": // Ctrl-U
		c.replaceDraft(0, len(c.draft), "")
	case "oversize":
		a.notice = "Invalid or oversized message (16 KiB max)"
		return true
	default:
		if k.name == "newline" {
			insert = "\n"
		} else if k.name == "\t" {
			insert = "    "
		}
		if insert == "" {
			return false
		}
		if len(insert)+len(c.draft) > plan.MaxModelPromptBytes || !utf8.ValidString(insert) {
			a.notice = "Invalid or oversized message (16 KiB max)"
			return true
		}
		if k.name == "paste" && strings.ContainsRune(insert, '\r') {
			insert = strings.ReplaceAll(strings.ReplaceAll(insert, "\r\n", "\n"), "\r", "\n")
		}
		c.replaceDraft(at, at, insert)
	}
	a.notice = ""
	return true
}

func (c *conversation) replaceDraft(start, end int, insert string) {
	if start == end && insert == "" {
		return
	}
	s := c.draft[:start] + insert + c.draft[end:]
	c.draft, c.cursor = s, start+len(insert)
	if s == "" {
		c.draftSource = modelKey{}
		return
	}
	// Editing can join the two sides into one cluster, for example when
	// deleting a newline before a combining mark. Advance to its boundary.
	if at := c.cursor; at > 0 && at < len(s) && s[at-1] != '\n' && s[at] != '\n' &&
		(s[at-1] >= utf8.RuneSelf || s[at] >= utf8.RuneSelf) {
		c.cursor = strings.LastIndexByte(s[:at], '\n') + 1
		for c.cursor < at {
			size, _ := nextChatCell(s[c.cursor:])
			c.cursor += size
		}
	}
}

func (a *console) draftLeft(at int) int {
	if at == 0 {
		return 0
	}
	s := a.chat.draft
	if s[at-1] == '\n' || s[at-1] < utf8.RuneSelf && (at == 1 || s[at-2] < utf8.RuneSelf) {
		return at - 1
	}
	lines := a.draftLines(a.width - 7)
	line := lines[caretLine(lines, at-1)]
	if at == line.end {
		return line.last
	}
	for i := line.start; ; {
		size, _ := nextChatCell(s[i:])
		if i+size >= at {
			return i
		}
		i += size
	}
}

func wordLeft(s string) int {
	start, word := 0, false
	for i := 0; i < len(s); {
		r, _ := utf8.DecodeRuneInString(s[i:])
		space := unicode.IsSpace(r)
		if !space && !word {
			start = i
		}
		word = !space
		size, _ := nextChatCell(s[i:])
		i += size
	}
	return start
}

func wordRight(s string) int {
	i, word := 0, false
	for i < len(s) {
		r, _ := utf8.DecodeRuneInString(s[i:])
		if unicode.IsSpace(r) {
			if word {
				break
			}
		} else {
			word = true
		}
		size, _ := nextChatCell(s[i:])
		i += size
	}
	return i
}

type draftLine struct {
	start, end int // Byte offsets in the unescaped draft.
	last       int // Start of the final cluster, or start for an empty row.
	columns    int
}

func (l draftLine) column(s string, at int) int {
	if at == l.end {
		return l.columns
	}
	return draftColumns(s[l.start:at])
}

type draftLayout struct {
	width int
	text  string
	lines []draftLine
}

func (a *console) draftLines(width int) []draftLine {
	// One visible escape can occupy up to ten columns.
	width = max(10, width)
	draft, layout := a.chat.draft, &a.editorLayout
	keep, start := 0, 0
	if layout.width == width {
		if layout.text == draft {
			return layout.lines
		}
		shared := min(len(draft), len(layout.text))
		if layout.text[:shared] == draft[:shared] {
			keep = caretLine(layout.lines, shared)
			// The final cluster may change width, including at a soft wrap.
			if keep > 0 && layout.lines[keep-1].end == layout.lines[keep].start {
				keep--
			}
			start = layout.lines[keep].start
		}
	}
	layout.width, layout.text = width, draft
	lines, cols, last := layout.lines[:keep], 0, start
	for i := start; i < len(draft); {
		if draft[i] == '\n' {
			lines = append(lines, draftLine{start, i, last, cols})
			i++
			start, cols, last = i, 0, i
			continue
		}
		size, w := nextChatCell(draft[i:])
		if cols+w > width {
			lines = append(lines, draftLine{start, i, last, cols})
			start, cols = i, 0
		}
		last, cols = i, cols+w
		i += size
	}
	layout.lines = append(lines, draftLine{start, len(draft), last, cols})
	return layout.lines
}

func draftColumns(s string) int {
	cols := 0
	for len(s) != 0 {
		size, width := nextChatCell(s)
		cols += width
		s = s[size:]
	}
	return cols
}

func draftOffset(s string, col int) int {
	for i := 0; i < len(s); {
		size, width := nextChatCell(s[i:])
		if col < width {
			return i
		}
		col -= width
		i += size
	}
	return len(s)
}

func caretLine(lines []draftLine, cursor int) int {
	return sort.Search(len(lines), func(i int) bool { return lines[i].start > cursor }) - 1
}

func (a *console) composerHeight() int {
	if a.busy() && !a.canDraft() || a.findActive() {
		return 1
	}
	return min(len(a.draftLines(a.width-7)), min(6, max(1, a.height/4)))
}

func (a *console) drawComposer(set func(int, string, string), top, height int) {
	if f := a.chat.latestFind(); f != nil {
		switch f.state {
		case findReview, findChoices, findShareReview:
			prompt := "> Decision: "
			if f.state == findReview {
				prompt = "> Scope: "
			}
			set(top, prompt+a.findScope, "1")
			a.caret, a.caretRow = len(prompt)+len(a.findScope)+3, top+1
			return
		case findSearching:
			set(top, "> Local search in progress", "2")
			return
		case findScanning, findPreviewing, findDeclining:
			set(top, "> Request in progress", "2")
			return
		}
	}
	if a.busy() && !a.canDraft() {
		set(top, ">  Draft paused while this request is in flight", "2")
		return
	}
	c := &a.chat
	if c.draft == "" {
		set(top, "> Message TukTuk or type /", "2")
		a.caret, a.caretRow = 5, top+1
		return
	}
	lines := a.draftLines(a.width - 7)
	i := caretLine(lines, c.cursor)
	first := max(0, min(i-height/2, len(lines)-height))
	for j, line := range lines[first : first+height] {
		prefix := "| "
		switch {
		case first+j == i:
			prefix = "> "
		case j == 0 && first != 0:
			prefix = "^ "
		case j == height-1 && first+height < len(lines):
			prefix = "v "
		}
		set(top+j, prefix+chatSafe(c.draft[line.start:line.end]), "1")
	}
	a.caret, a.caretRow = 5+lines[i].column(c.draft, c.cursor), top+i-first+1
}
