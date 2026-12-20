package tui

import (
	"sort"
	"strconv"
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
	lo, hi, insert := c.cursor, c.cursor, k.text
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
		i := caretLine(lines, c.cursor)
		if len(lines) == 1 {
			c.recallDraft(-step)
		} else if next := i + step; next >= 0 && next < len(lines) {
			if c.goal == 0 {
				c.goal = draftColumns(c.draft[lines[i].start:c.cursor]) + 1
			}
			end := lines[next].end
			if next+1 < len(lines) && lines[next+1].start == end {
				// At a soft wrap the shared boundary belongs to the next row.
				_, size := utf8.DecodeLastRuneInString(c.draft[lines[next].start:end])
				end -= size
			}
			c.cursor = lines[next].start + draftOffset(c.draft[lines[next].start:end], c.goal-1)
		}
	case "history-up":
		c.recallDraft(1)
	case "history-down":
		c.recallDraft(-1)
	case "left":
		_, size := utf8.DecodeLastRuneInString(c.draft[:lo])
		c.cursor -= size
	case "right":
		_, size := utf8.DecodeRuneInString(c.draft[hi:])
		c.cursor += size
	case "word-left":
		c.cursor = wordLeft(c.draft[:lo])
	case "word-right":
		text := c.draft[hi:]
		word := false
		for i, r := range text {
			if unicode.IsSpace(r) {
				if word {
					text = text[:i]
					break
				}
			} else {
				word = true
			}
		}
		c.cursor += len(text)
	case "home", "\x01":
		c.cursor = strings.LastIndexByte(c.draft[:lo], '\n') + 1
	case "end", "\x05":
		if i := strings.IndexByte(c.draft[hi:], '\n'); i >= 0 {
			c.cursor += i
		} else {
			c.cursor = len(c.draft)
		}
	case "backspace":
		_, size := utf8.DecodeLastRuneInString(c.draft[:lo])
		c.replaceDraft(lo-size, hi, "")
	case "delete":
		_, size := utf8.DecodeRuneInString(c.draft[hi:])
		c.replaceDraft(lo, hi+size, "")
	case "\x17": // Ctrl-W
		c.replaceDraft(wordLeft(c.draft[:lo]), hi, "")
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
		c.replaceDraft(lo, hi, insert)
	}
	a.notice = ""
	return true
}

func (c *conversation) replaceDraft(start, end int, insert string) {
	if start != end || insert != "" {
		c.draft = c.draft[:start] + insert + c.draft[end:]
		c.cursor = start + len(insert)
	}
}

func wordLeft(s string) int {
	word := false
	for len(s) > 0 {
		r, size := utf8.DecodeLastRuneInString(s)
		if unicode.IsSpace(r) {
			if word {
				break
			}
		} else {
			word = true
		}
		s = s[:len(s)-size]
	}
	return len(s)
}

type draftLine struct {
	start, end int // Byte offsets in the unescaped draft.
	text       string
}

type draftLayout struct {
	width int
	text  string
	lines []draftLine
}

func (a *console) draftLines(width int) []draftLine {
	// Each escaped rune must fit even while the small-screen fallback is active.
	width = max(10, width)
	draft, layout := a.chat.draft, &a.editorLayout
	if layout.width == width && layout.text == draft {
		return layout.lines
	}
	clear(layout.lines)
	layout.width, layout.text, layout.lines = width, draft, layout.lines[:0]
	start, cols := 0, 0
	for i, r := range draft {
		if r == '\n' {
			layout.add(start, i)
			start, cols = i+1, 0
			continue
		}
		w := runeColumns(r)
		if cols+w > width {
			layout.add(start, i)
			start, cols = i, 0
		}
		cols += w
	}
	layout.add(start, len(draft))
	return layout.lines
}

func (d *draftLayout) add(start, end int) {
	s := d.text[start:end]
	for i, r := range s {
		if r >= ' ' && r <= '~' {
			continue
		}
		var b strings.Builder
		b.Grow(len(s))
		b.WriteString(s[:i])
		for _, r := range s[i:] {
			if r >= ' ' && r <= '~' {
				b.WriteByte(byte(r))
			} else {
				var buf [12]byte
				q := strconv.AppendQuoteRuneToASCII(buf[:0], r)
				b.Write(q[1 : len(q)-1])
			}
		}
		s = b.String()
		break
	}
	d.lines = append(d.lines, draftLine{start, end, s})
}

func runeColumns(r rune) int {
	if r >= ' ' && r <= '~' {
		return 1
	}
	var buf [12]byte
	return len(strconv.AppendQuoteRuneToASCII(buf[:0], r)) - 2
}

func draftColumns(s string) int {
	cols := 0
	for _, r := range s {
		cols += runeColumns(r)
	}
	return cols
}

func draftOffset(s string, col int) int {
	for i, r := range s {
		col -= runeColumns(r)
		if col < 0 {
			return i
		}
	}
	return len(s)
}

func caretLine(lines []draftLine, cursor int) int {
	return sort.Search(len(lines), func(i int) bool { return lines[i].start > cursor }) - 1
}

func (a *console) composerHeight() int {
	if a.busy() {
		return 1
	}
	return min(len(a.draftLines(a.width-7)), min(6, max(1, a.height/4)))
}

func (a *console) drawComposer(set func(int, string, string), top, height int) {
	if a.busy() {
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
		set(top+j, prefix+line.text, "1")
	}
	a.caret, a.caretRow = 5+draftColumns(c.draft[lines[i].start:c.cursor]), top+i-first+1
}
