package tui

import (
	"sort"
	"strings"
)

const (
	chatItalic uint8 = iota + 1
	chatStrong
	chatStrongItalic
	chatInlineCode
)

type chatSpan struct {
	start, end int // byte offsets in sanitized, marker-free text
	kind       uint8
}

type transcriptInline struct {
	row, first, end int
	serial          uint64
}

type transcriptPaint struct {
	serial uint64
	text   string
	amber  bool
}

func (t *transcriptLayout) styledRow(row int, amber bool) string {
	i := sort.Search(len(t.inline), func(i int) bool { return t.inline[i].row >= row })
	if i == len(t.inline) || t.inline[i].row != row {
		return ""
	}
	spans := &t.inline[i]
	var cache *transcriptPaint
	if len(t.inlinePaint) != 0 {
		cache = &t.inlinePaint[row%len(t.inlinePaint)]
		if cache.serial == spans.serial && cache.amber == amber {
			return cache.text
		}
	}
	text := t.rows[row]
	base := transcriptStyles[t.styles[row]]
	if amber && strings.HasSuffix(base, "36") {
		base = base[:len(base)-2] + "33"
	}
	var b strings.Builder
	b.Grow(len(text) + 20*(spans.end-spans.first) + 10)
	if base != "" {
		b.WriteString("\x1b[")
		b.WriteString(base)
		b.WriteByte('m')
	}
	at := 0
	for _, s := range t.segments[spans.first:spans.end] {
		b.WriteString(text[at:s.start])
		switch s.kind {
		case chatItalic:
			b.WriteString("\x1b[3m")
		case chatStrong:
			b.WriteString("\x1b[1m")
		case chatStrongItalic:
			b.WriteString("\x1b[1;3m")
		case chatInlineCode:
			if amber {
				b.WriteString("\x1b[22;33m")
			} else {
				b.WriteString("\x1b[22;36m")
			}
		}
		b.WriteString(text[s.start:s.end])
		b.WriteString("\x1b[0")
		if base != "" && s.end != len(text) {
			b.WriteByte(';')
			b.WriteString(base)
		}
		b.WriteByte('m')
		at = s.end
	}
	if at < len(text) {
		b.WriteString(text[at:])
		b.WriteString("\x1b[0m")
	}
	rendered := b.String()
	if cache != nil {
		*cache = transcriptPaint{spans.serial, rendered, amber}
	}
	return rendered
}

func (t *transcriptLayout) wrapInline(s, prefix, rest string, style uint8) {
	text, spans := chatInline(s, t.scratch[:0])
	t.scratch = spans[:0]
	t.wrap(text, prefix, rest, style, true, spans)
}

func (t *transcriptLayout) wrap(s, prefix, rest string, style uint8, words bool, spans []chatSpan) {
	if t.fittingWidth != 0 {
		// Sanitized rows never use more cells than bytes. Keep a cheap
		// upper bound for reuse rather than measuring every unwrapped row.
		t.fittingWidth = max(t.fittingWidth, len(prefix)+len(s))
		if t.fittingWidth > t.width {
			t.fittingWidth = 0
		}
	}
	columns, remaining := t.width-cellWidth(prefix), t.width-cellWidth(rest)
	for at := 0; ; {
		end, next := chatWrapPart(s[at:], columns, words)
		first := len(t.segments)
		for len(spans) != 0 && spans[0].end <= at {
			spans = spans[1:]
		}
		for _, v := range spans {
			if v.start >= at+end {
				break
			}
			start := len(prefix) + max(0, v.start-at)
			stop := len(prefix) + min(end, v.end-at)
			if start < stop {
				t.segments = append(t.segments, chatSpan{start, stop, v.kind})
			}
		}
		t.addSpanRow(prefix+s[at:at+end], style, first)
		at += next
		if at == len(s) {
			return
		}
		prefix, columns = rest, remaining
	}
}

func (t *transcriptLayout) addSpanRow(text string, style uint8, first int) {
	if first != len(t.segments) {
		t.inlineSerial++
		t.inline = append(t.inline, transcriptInline{row: len(t.rows), first: first, end: len(t.segments), serial: t.inlineSerial})
	}
	t.add(text, style)
}

func chatWrapPart(s string, columns int, words bool) (end, next int) {
	end = cellCut(s, max(1, columns))
	if end == 0 && len(s) != 0 {
		end, _ = nextCell(s)
	}
	if words && end < len(s) {
		indent := end - len(strings.TrimLeft(s[:end], " "))
		for i := strings.LastIndexByte(s[:end+1], ' '); i > indent; i = strings.LastIndexByte(s[:i], ' ') {
			if size, _ := nextCell(s[i:]); size == 1 {
				return i, i + 1
			}
		}
	}
	return end, end
}

// Only balanced, unambiguous spans become styling. Everything else remains
// literal—including HTML, link destinations, and unfinished stream markers.
func chatInline(src string, spans []chatSpan) (string, []chatSpan) {
	src = chatSafe(src)
	var b strings.Builder
	copied := 0
	first := len(spans)
	for scan := 0; scan < len(src); {
		i := strings.IndexAny(src[scan:], "*_`\\")
		if i < 0 {
			break
		}
		i += scan
		marker := src[i]
		scan = i + 1
		if marker == '\\' {
			if scan < len(src) && strings.IndexByte("\\*_`|", src[scan]) >= 0 {
				if copied == 0 {
					b.Grow(len(src))
				}
				b.WriteString(src[copied:i])
				b.WriteByte(src[scan])
				scan++
				copied = scan
			}
			continue
		}
		for scan < len(src) && src[scan] == marker {
			scan++
		}
		count := scan - i
		if scan == len(src) || !chatBareMarker(src, scan) ||
			marker != '`' && (count > 3 || chatSpace(src[scan]) || marker == '_' && i > 0 && chatWordByte(src[i-1])) {
			continue
		}
		close := chatInlineEnd(src, scan, marker, count)
		if close <= scan {
			continue
		}
		content := src[scan:close]
		kind := uint8(count)
		if marker == '`' {
			kind = chatInlineCode
			if content[0] == ' ' && content[len(content)-1] == ' ' && strings.TrimSpace(content) != "" {
				content = content[1 : len(content)-1]
			}
		}
		if copied == 0 {
			b.Grow(len(src))
		}
		b.WriteString(src[copied:i])
		begin := b.Len()
		b.WriteString(content)
		spans = append(spans, chatSpan{begin, b.Len(), kind})
		scan = close + count
		copied = scan
	}
	if copied == 0 {
		return src, spans
	}
	b.WriteString(src[copied:])
	text := b.String()
	for _, v := range spans[first:] {
		if chatUnicodeEdge(text, v.start) || chatUnicodeEdge(text, v.end) {
			spans = chatClusterSpans(text, spans, first)
			break
		}
	}
	return text, spans
}

func chatUnicodeEdge(text string, i int) bool {
	return i > 0 && i < len(text) && (text[i-1]|text[i]) >= 0x80
}

// Removing a delimiter can bring parts of one display cluster together.
// Never insert an SGR boundary inside that cluster.
func chatClusterSpans(text string, spans []chatSpan, first int) []chatSpan {
	out, at := spans[:first], 0
	for _, v := range spans[first:] {
		if at >= v.end {
			continue
		}
		for at < v.start {
			size, _ := nextCell(text[at:])
			if at+size > v.start {
				break
			}
			at += size
		}
		start := at
		for at < v.end {
			size, _ := nextCell(text[at:])
			at += size
		}
		out = append(out, chatSpan{start, at, v.kind})
	}
	return out
}

func chatInlineEnd(src string, from int, marker byte, count int) int {
	for i := from; i < len(src); {
		rel := strings.IndexByte(src[i:], marker)
		if rel < 0 {
			break
		}
		start := i + rel
		i = start + 1
		if marker != '`' && chatEscaped(src, start) {
			continue
		}
		for i < len(src) && src[i] == marker {
			i++
		}
		if marker == '`' {
			if i-start == count && chatBareMarker(src, i) {
				return start
			}
			continue
		}
		if i-start == count && chatBareMarker(src, i) && !chatSpace(src[start-1]) && (marker != '_' || i == len(src) || !chatWordByte(src[i])) {
			return start
		}
		// Crossing a second ambiguous run risks hiding the writer's markers.
		break
	}
	return -1
}

func chatBareMarker(s string, end int) bool {
	if end == len(s) || s[end] < 0x80 {
		return true
	}
	size, _ := nextCell(s[end-1:])
	return size == 1
}

func chatEscaped(s string, i int) bool {
	end := i
	for i > 0 && s[i-1] == '\\' {
		i--
	}
	return (end-i)%2 != 0
}

func chatWordByte(b byte) bool {
	return b >= 0x80 || b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z'
}
