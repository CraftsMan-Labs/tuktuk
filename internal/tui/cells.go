package tui

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	cellOther = iota
	cellControl
	cellCR
	cellLF
	cellExtend
	cellZWJ
	cellRegional
	cellPrepend
	cellSpacingMark
	cellL
	cellV
	cellT
	cellLV
	cellLVT
)

const (
	cellBreakMask   = 15
	cellWide        = 1 << 4
	cellEmoji       = 1 << 5
	cellPictograph  = 1 << 6
	cellConsonant   = 1 << 7
	cellIndicExtend = 2 << 7
	cellLinker      = 3 << 7
	cellIndicMask   = 3 << 7
	cellPropBits    = 9
	cellPropMask    = 1<<cellPropBits - 1
)

func cellProperties(r rune) uint32 {
	if r < utf8.RuneSelf {
		switch {
		case r == '\r':
			return cellCR
		case r == '\n':
			return cellLF
		case r < ' ' || r == 0x7f:
			return cellControl
		case keycapBase(r):
			return cellEmoji
		default:
			return cellOther
		}
	}
	// Most non-ASCII prose needs no table search. Ambiguous-width Latin
	// characters use one cell, like the rest of the ambiguous-width ranges.
	if 0x00c0 <= r && r <= 0x02ff {
		return cellOther
	}
	if 0x4e00 <= r && r <= 0x9fff {
		return cellWide
	}
	if 0xac00 <= r && r <= 0xd7a3 {
		if (r-0xac00)%28 == 0 {
			return cellWide | cellLV
		}
		return cellWide | cellLVT
	}
	lo, hi := 0, len(cellPropertyRuns)
	for hi-lo > 1 {
		mid := lo + (hi-lo)/2
		if cellPropertyRuns[mid]>>cellPropBits <= uint32(r) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return cellPropertyRuns[lo] & cellPropMask
}

func keycapBase(r rune) bool { return r == '#' || r == '*' || ('0' <= r && r <= '9') }

func cellASCII(s string, at int) bool {
	// The last ASCII byte before a non-ASCII byte can carry a mark or VS16.
	return ' ' <= s[at] && s[at] <= '~' && (at+1 == len(s) || s[at+1] < utf8.RuneSelf)
}

func printableChatRune(r rune, size int) bool {
	return (r != utf8.RuneError || size > 1) && unicode.IsPrint(r)
}

func appendChatEscape(b []byte, s string) []byte {
	r, n := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError && n == 1 {
		const hex = "0123456789abcdef"
		return append(b, '\\', 'x', hex[s[0]>>4], hex[s[0]&15])
	}
	q := strconv.AppendQuoteRuneToASCII(b, r)
	return q[1 : len(q)-1]
}

// chatSafe is the single-row counterpart to printable: it preserves visible
// Unicode, but quotes controls, bidi formats and malformed bytes. Invisible
// joiners and tag characters are retained only within their display sequences.
func chatSafe(s string) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(s); {
		if cellASCII(s, i) {
			i++
			continue
		}
		size, _, escaped := scanCell(s[i:], true)
		if escaped {
			if last == 0 {
				b.Grow(len(s))
			}
			b.WriteString(s[last:i])
			var buf [12]byte
			b.Write(appendChatEscape(buf[:0], s[i:i+size]))
			last = i + size
		}
		i += size
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// nextChatCell measures one unit of raw composer input as chatSafe displays it.
func nextChatCell(s string) (size, width int) {
	size, width, _ = scanCell(s, true)
	return
}

// nextCell returns the byte length and terminal width of the leading cluster.
// Its input is plain text, not ANSI-decorated text.
func nextCell(s string) (size, width int) {
	size, width, _ = scanCell(s, false)
	return
}

func scanCell(s string, raw bool) (size, width int, escaped bool) {
	if s == "" {
		return 0, 0, false
	}
	if cellASCII(s, 0) {
		return 1, 1, false
	}
	first, size := utf8.DecodeRuneInString(s)
	p := cellProperties(first)
	prev := p & cellBreakMask
	if raw && (!printableChatRune(first, size) || ((prev == cellExtend || prev == cellSpacingMark) && !emojiModifier(first))) {
		// An orphan mark could attach to the last digit of a visible escape.
		var buf [12]byte
		return size, len(appendChatEscape(buf[:0], s[:size])), true
	}
	if p&cellWide != 0 {
		width = 2
	} else if !controlBreak(prev) && prev != cellExtend && prev != cellZWJ && prev != cellV && prev != cellT {
		width = 1
	}
	pictographic, pictographicJoin := p&cellPictograph != 0, false
	regionalOdd := prev == cellRegional
	indic := uint8(0)
	if p&cellIndicMask == cellConsonant {
		indic = 1
	}
	if raw && first == 0x1f3f4 {
		// Emoji subdivision flags use a bounded, terminated tag sequence.
		size += emojiFlagTags(s[size:])
	}
	for size < len(s) {
		r, n := utf8.DecodeRuneInString(s[size:])
		q := cellProperties(r)
		curr := q & cellBreakMask
		if raw && !printableChatRune(r, n) {
			if curr != cellZWJ || (!pictographic && indic != 2) || size+n == len(s) {
				break
			}
			next, m := utf8.DecodeRuneInString(s[size+n:])
			props := cellProperties(next)
			if !printableChatRune(next, m) || !(pictographic && props&cellPictograph != 0 || indic == 2 && props&cellIndicMask == cellConsonant) {
				break
			}
		}
		pictographPair := prev == cellZWJ && pictographicJoin && q&cellPictograph != 0
		regionalPair := prev == cellRegional && curr == cellRegional && regionalOdd
		switch {
		case prev == cellCR && curr == cellLF:
		case controlBreak(prev) || controlBreak(curr):
			return size, width, false
		case hangulJoin(prev, curr), curr == cellExtend, curr == cellZWJ, curr == cellSpacingMark, prev == cellPrepend,
			indic == 2 && q&cellIndicMask == cellConsonant, pictographPair, regionalPair:
		default:
			return size, width, false
		}
		if pictographPair || regionalPair || r == 0xfe0f && p&cellEmoji != 0 ||
			r == 0x20e3 && keycapBase(first) || emojiModifier(r) && p&cellPictograph != 0 ||
			q&cellWide != 0 && curr != cellExtend {
			width = 2
		}
		pictographicJoin = curr == cellZWJ && pictographic
		if curr != cellExtend {
			pictographic = q&cellPictograph != 0
		}
		regionalOdd = curr == cellRegional && !regionalOdd
		switch q & cellIndicMask {
		case cellConsonant:
			indic = 1
		case cellIndicExtend:
		case cellLinker:
			if indic != 0 {
				indic = 2
			}
		default:
			indic = 0
		}
		prev = curr
		size += n
	}
	return size, width, false
}

func controlBreak(p uint32) bool { return cellControl <= p && p <= cellLF }

func hangulJoin(a, b uint32) bool {
	switch a {
	case cellL:
		return b == cellL || b == cellV || b == cellLV || b == cellLVT
	case cellLV, cellV:
		return b == cellV || b == cellT
	case cellLVT, cellT:
		return b == cellT
	default:
		return false
	}
}

func emojiModifier(r rune) bool { return 0x1f3fb <= r && r <= 0x1f3ff }

func emojiFlagTags(s string) int {
	const tagLimit = 8
	var i, digits int
	for i < len(s) && digits <= tagLimit {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == 0xe007f && digits >= 2 {
			return i + n
		}
		if !(0xe0061 <= r && r <= 0xe007a || 0xe0030 <= r && r <= 0xe0039) {
			break
		}
		i += n
		digits++
	}
	return 0
}

// measureCells returns both the cut and width of its prefix, avoiding a second
// walk through wide text when callers need to fill out a cell-aligned field.
func measureCells(s string, limit int) (end, width int) {
	for end < len(s) {
		if cellASCII(s, end) {
			if width == limit {
				break
			}
			end++
			width++
			continue
		}
		n, w := nextCell(s[end:])
		if w > limit-width {
			break
		}
		end += n
		width += w
	}
	return
}

func cellWidth(s string) int {
	// Width cannot exceed the byte length for unstyled, sanitized text.
	_, width := measureCells(s, len(s))
	return width
}

func cellCut(s string, columns int) int {
	if len(s) <= columns {
		return len(s)
	}
	end, _ := measureCells(s, max(0, columns))
	return end
}
