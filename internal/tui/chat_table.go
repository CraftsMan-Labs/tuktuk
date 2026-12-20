package tui

import (
	"strconv"
	"strings"
)

// Widths are fixed by the header and terminal, so appending a row never
// disturbs earlier rows. Very wide tables become numbered, stacked fields.
const chatTableLimit = 16

type chatTable struct {
	count  int
	widths [chatTableLimit]uint8
	align  [chatTableLimit]int8
}

func tableCandidate(s string) bool {
	if !strings.ContainsRune(s, '|') {
		return false
	}
	line := strings.TrimLeft(s, " ")
	if len(s)-len(line) > 3 || line[0] == '>' {
		return false
	}
	if marker, _, _ := chatFence(line); marker != 0 {
		return false
	}
	if _, level := chatHeadingText(line); level != 0 {
		return false
	}
	marker, _ := chatList(line)
	return marker == ""
}

func chatPipeCells(line string, cells *[chatTableLimit]string) int {
	if !tableCandidate(line) {
		return 0
	}
	line = strings.Trim(line, " \t")
	start, count := 0, 0
	pipe := false
	for i := 0; ; {
		n := strings.IndexByte(line[i:], '|')
		if n < 0 {
			break
		}
		i += n
		if !chatEscaped(line, i) {
			pipe = true
			if i != 0 {
				if count == len(cells) {
					return 0
				}
				cells[count] = strings.Trim(line[start:i], " \t")
				count++
			}
			start = i + 1
		}
		i++
	}
	if !pipe {
		return 0
	}
	if start < len(line) {
		if count == len(cells) {
			return 0
		}
		cells[count] = strings.Trim(line[start:], " \t")
		count++
	}
	return count
}

func chatTableAlign(s string) (int8, bool) {
	left, right := strings.HasPrefix(s, ":"), strings.HasSuffix(s, ":")
	line := strings.TrimSuffix(strings.TrimPrefix(s, ":"), ":")
	if line == "" || strings.TrimLeft(line, "-") != "" {
		return 0, false
	}
	if left && right {
		return 0, true
	}
	if right {
		return 1, true
	}
	return -1, true
}

func (t *transcriptLayout) openTable(table *chatTable, header, delimiter string) bool {
	var titles, dividers [chatTableLimit]string
	count := chatPipeCells(header, &titles)
	if count == 0 {
		return false
	}
	n := chatPipeCells(delimiter, &dividers)
	if n == 0 && count == 1 {
		dividers[0], n = strings.Trim(delimiter, " \t"), 1
	}
	if n != count {
		return false
	}
	var headerCells [chatTableLimit]chatTableCell
	var spans []chatSpan
	var next chatTable
	next.count = count
	for i, divider := range dividers[:count] {
		align, ok := chatTableAlign(divider)
		if !ok {
			return false
		}
		next.align[i] = align
	}
	available := t.width - 2 - 3*(count-1)
	if available >= 4*count {
		spans = t.tableCells(titles[:count], &headerCells)
		var targets [chatTableLimit]int
		for i, cell := range headerCells[:count] {
			next.widths[i] = 4
			targets[i] = max(min(24, available/count), min(48, cellWidth(cell.text)))
		}
		for spare := available - 4*count; spare > 0; {
			before := spare
			for i := 0; i < count && spare > 0; i++ {
				if int(next.widths[i]) < targets[i] {
					next.widths[i]++
					spare--
				}
			}
			if spare == before {
				break
			}
		}
	}
	*table = next
	t.fittingWidth = 0
	if table.widths[0] == 0 {
		table.render(t, titles[:count], transcriptTableHead)
	} else {
		table.grid(t, &headerCells, spans, transcriptTableHead)
		var rule strings.Builder
		rule.WriteString("  ")
		for i, width := range table.widths[:count] {
			if i != 0 {
				rule.WriteString("─┼─")
			}
			for range width {
				rule.WriteRune('─')
			}
		}
		t.add(rule.String(), transcriptTableRule)
	}
	return true
}

type chatTableCell struct {
	text           string
	at, first, end int
}

func (table *chatTable) render(t *transcriptLayout, source []string, style uint8) {
	if table.widths[0] == 0 || len(source) > table.count {
		if style != transcriptTableHead {
			t.add("", transcriptBody)
		}
		for i, raw := range source {
			index := strconv.Itoa(i + 1)
			t.wrapInline(raw, "  "+index+". ", "    "+strings.Repeat(" ", len(index)), style)
		}
		return
	}
	var cells [chatTableLimit]chatTableCell
	spans := t.tableCells(source, &cells)
	table.grid(t, &cells, spans, style)
}

func (t *transcriptLayout) tableCells(source []string, cells *[chatTableLimit]chatTableCell) []chatSpan {
	spans := t.tableScratch[:0]
	for i, raw := range source {
		first := len(spans)
		var text string
		text, spans = chatInline(raw, spans)
		cells[i] = chatTableCell{text: text, first: first, end: len(spans)}
	}
	t.tableScratch = spans[:0]
	return spans
}

func (table *chatTable) grid(t *transcriptLayout, cells *[chatTableLimit]chatTableCell, spans []chatSpan, style uint8) {
	size := 2 + 5*(table.count-1)
	for _, width := range table.widths[:table.count] {
		size += int(width)
	}
	for more := true; more; {
		more = false
		first := len(t.segments)
		var row strings.Builder
		row.Grow(size)
		row.WriteString("  ")
		for i := range table.count {
			if i != 0 {
				row.WriteString(" │ ")
			}
			c := &cells[i]
			width := int(table.widths[i])
			end, next := chatWrapPart(c.text[c.at:], width, true)
			text := c.text[c.at : c.at+end]
			pad := width - cellWidth(text)
			left := 0
			if table.align[i] == 0 {
				left = pad / 2
			} else if table.align[i] == 1 {
				left = pad
			}
			for range left {
				row.WriteByte(' ')
			}
			at := row.Len()
			for c.first < c.end && spans[c.first].end <= c.at {
				c.first++
			}
			for _, s := range spans[c.first:c.end] {
				if s.start >= c.at+end {
					break
				}
				start := at + max(0, s.start-c.at)
				stop := at + min(end, s.end-c.at)
				if start < stop {
					t.segments = append(t.segments, chatSpan{start, stop, s.kind})
				}
			}
			row.WriteString(text)
			if i < table.count-1 {
				for range pad - left {
					row.WriteByte(' ')
				}
			}
			c.at += next
			more = more || c.at < len(c.text)
		}
		t.addSpanRow(row.String(), style, first)
	}
}
