package tui

import (
	"strings"
	"testing"
)

func TestDisplayCellsKeepClustersWhole(t *testing.T) {
	for _, tc := range []struct {
		text string
		cols int
	}{
		{"e\u0301", 1},
		{"界", 2},
		{"🇺🇳", 2},
		{"👩🏽‍💻", 2},
		{"1\ufe0f\u20e3", 2},
		{"\u1100\u1161\u11a8", 2},
		{"क्ष", 1},
		{"♥\ufe0e", 1},
		{"♥\ufe0f", 2},
	} {
		s := tc.text + "x"
		if n, width := nextCell(s); n != len(tc.text) || width != tc.cols {
			t.Errorf("first cluster of %q = (%d bytes, %d columns), want (%d, %d)", s, n, width, len(tc.text), tc.cols)
		}
		if cut := cellCut(s, tc.cols-1); cut != 0 {
			t.Errorf("clipping %q cut its first cluster at byte %d", s, cut)
		}
		if cut := cellCut(s, tc.cols); cut != len(tc.text) {
			t.Errorf("clipping %q retained %q, want %q", s, s[:cut], tc.text)
		}
	}
	if got := align("界界界界", "右", 9); got != "界...  右" {
		t.Fatalf("misaligned field: %q", got)
	}
}

func TestChatCellEscapesPreserveMeasuredColumns(t *testing.T) {
	raw := "cafe\u0301 界 👩🏽‍💻 \x01\ufe0f\u20e3 \x1b[31m\t\u009b\u202e\u2067\u200d\xff"
	want := "cafe\u0301 界 👩🏽‍💻 " + `\x01\ufe0f\u20e3 \x1b[31m\t\u009b\u202e\u2067\u200d\xff`
	got := chatSafe(raw)
	if got != want || chatSafe(got) != want {
		t.Fatalf("chatSafe(%q) = %q, want %q", raw, got, want)
	}
	var width int
	for remaining := raw; remaining != ""; {
		n, columns := nextChatCell(remaining)
		if n <= 0 || n > len(remaining) {
			t.Fatalf("raw cell of %q did not advance safely: %d", remaining, n)
		}
		width += columns
		remaining = remaining[n:]
	}
	if width != cellWidth(want) {
		t.Fatalf("raw composer measured %d cells, display uses %d", width, cellWidth(want))
	}
}

func TestChatPaintTracksThemeAndHidesStyledRowsInOverlays(t *testing.T) {
	a := console{height: 15, width: 70}
	a.chat.messages = []string{"question", "回答 `鍵` **強調**\x1b[31m\u202e"}
	a.chat.draft = "次は 👩🏽‍💻"
	a.chat.cursor = len(a.chat.draft)
	a.openChat()
	frame := func() string { return strings.Join(a.frame(), "\n") }
	got := frame()
	if !strings.Contains(got, "\x1b[22;36m鍵") || !strings.Contains(got, a.chat.draft) ||
		!strings.Contains(got, `\x1b[31m\u202e`) || strings.Contains(got, "\x1b[31m") {
		t.Fatalf("wrong chat display: %q", got)
	}
	a.omtStyle.theme = "amber"
	if got := frame(); !strings.Contains(got, "\x1b[22;33m鍵") || strings.Contains(got, "\x1b[22;36m鍵") {
		t.Fatalf("stale color after changing theme: %q", got)
	}
	a.plain = true
	if got := frame(); strings.Contains(got, "\x1b") || !strings.Contains(got, "回答 鍵 強調") {
		t.Fatalf("styled or escaped printable Unicode in plain chat: %q", got)
	}
	a.plain = false
	a.layer = "help"
	a.rebuild()
	if got := frame(); strings.Contains(got, "鍵") || strings.Contains(got, a.chat.draft) {
		t.Fatalf("chat leaked into an overlay: %q", got)
	}
}
