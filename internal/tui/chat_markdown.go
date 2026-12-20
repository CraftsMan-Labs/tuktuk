package tui

import "strings"

// The checkpoint owns complete source lines only. A possible table header is
// held for one line, and the unfinished line is rendered from a copy of state.
type chatMarkdown struct {
	read, row int
	fits      int
	header    string
	fence     byte
	fenceSize int
	table     chatTable
}

func (m *chatMarkdown) lines(t *transcriptLayout, text string) {
	for m.read < len(text) {
		i := strings.IndexByte(text[m.read:], '\n')
		if i < 0 {
			break
		}
		end := m.read + i
		m.line(t, strings.TrimSuffix(text[m.read:end], "\r"))
		m.read = end + 1
	}
}

func (m chatMarkdown) preview(t *transcriptLayout, text string) {
	if m.read < len(text) {
		m.line(t, text[m.read:])
	}
	if m.header != "" {
		t.prose(m.header)
	}
	if t.rows[len(t.rows)-1] != "" {
		t.add("", transcriptBody)
	}
}

func (m *chatMarkdown) line(t *transcriptLayout, line string) {
	if m.table.count != 0 {
		var cells [chatTableLimit]string
		if count := chatPipeCells(line, &cells); count > 0 {
			m.table.render(t, cells[:count], transcriptBody)
			return
		}
		m.table.count = 0
	}
	if m.header != "" {
		header := m.header
		m.header = ""
		if t.openTable(&m.table, header, line) {
			return
		}
		t.prose(header)
	}
	marker, size, tail := chatFence(line)
	if m.fence != 0 {
		if marker == m.fence && size >= m.fenceSize && tail == "" {
			m.fence = 0
			return
		}
		if strings.ContainsRune(line, '\t') {
			line = strings.ReplaceAll(line, "\t", "    ")
		}
		t.wrap(chatSafe(line), "  │ ", "  │ ", transcriptCode, false, nil)
		return
	}
	if marker != 0 && (marker != '`' || !strings.ContainsRune(tail, '`')) {
		m.fence, m.fenceSize = marker, size
		if tail == "" {
			t.add("  code", transcriptCodeLabel)
		} else {
			t.wrap(chatSafe(tail), "  code · ", "         ", transcriptCodeLabel, true, nil)
		}
		return
	}
	if tableCandidate(line) {
		m.header = line
		return
	}
	t.prose(line)
}

func chatFence(s string) (marker byte, size int, tail string) {
	line := strings.TrimLeft(s, " ")
	if len(s)-len(line) > 3 || len(line) < 3 || line[0] != '`' && line[0] != '~' {
		return 0, 0, ""
	}
	n := 1
	for n < len(line) && line[n] == line[0] {
		n++
	}
	if n < 3 {
		return 0, 0, ""
	}
	return line[0], n, strings.Trim(line[n:], " \t")
}

func (t *transcriptLayout) prose(line string) {
	if line == "" {
		t.add("", transcriptBody)
		return
	}
	prefix, style := "  ", transcriptBody
	trimmed := strings.TrimLeft(line, " ")
	for depth := 0; depth < 8 && len(line)-len(trimmed) <= 3; depth++ {
		if trimmed != ">" && !strings.HasPrefix(trimmed, "> ") && !strings.HasPrefix(trimmed, ">\t") {
			break
		}
		prefix += "│ "
		style = transcriptQuote
		line = trimmed[1:]
		if len(line) != 0 {
			line = line[1:]
		}
		trimmed = strings.TrimLeft(line, " ")
	}
	if len(line)-len(trimmed) <= 3 {
		if title, level := chatHeadingText(trimmed); level != 0 {
			style = transcriptMinorHeading
			if level == 1 {
				style = transcriptHeading
			} else if level == 2 {
				style = transcriptSubheading
			}
			t.wrapInline(title, prefix, prefix, style)
			return
		}
	}
	if marker, body := chatList(trimmed); marker != "" {
		prefix += strings.Repeat(" ", min(len(line)-len(trimmed), 8))
		hanging := len(marker) + 1
		if len(marker) == 1 {
			marker = "•"
		}
		t.wrapInline(body, prefix+marker+" ", prefix+strings.Repeat(" ", hanging), transcriptBody)
		return
	}
	t.wrapInline(line, prefix, prefix, style)
}

func chatHeadingText(line string) (string, int) {
	rest := strings.TrimLeft(line, "#")
	level := len(line) - len(rest)
	if level == 0 || level > 6 || len(rest) == 0 || !chatSpace(rest[0]) {
		return "", 0
	}
	text := strings.Trim(rest, " \t")
	if bare := strings.TrimRight(text, "#"); len(bare) != 0 && chatSpace(bare[len(bare)-1]) {
		text = strings.TrimRight(bare, " \t")
	}
	return text, level
}

func chatList(line string) (marker, body string) {
	if len(line) < 2 {
		return "", ""
	}
	n := 1
	switch line[0] {
	case '-', '*', '+':
	default:
		n = 0
		for n < len(line) && n < 9 && line[n] >= '0' && line[n] <= '9' {
			n++
		}
		if n == 0 || n >= len(line) || line[n] != '.' && line[n] != ')' {
			return "", ""
		}
		n++
	}
	if n >= len(line) || !chatSpace(line[n]) {
		return "", ""
	}
	return line[:n], strings.TrimLeft(line[n:], " \t")
}

func chatSpace(b byte) bool { return b == ' ' || b == '\t' }
