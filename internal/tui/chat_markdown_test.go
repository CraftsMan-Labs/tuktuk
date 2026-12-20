package tui

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestChatMarkdownPreservesUnicodeAndControlSafety(t *testing.T) {
	layout := transcriptLayout{width: 43}
	const family = "👩‍👩‍👧‍👦"
	repeated := strings.Repeat("東京"+family+"e\u0301", 14)
	layout.message("Assistant", "# Résumé ###\n- *Hello* **world** `a_b`\n> > *🇦*🇧\n\n```go\n\tprintln(\"**literal**\")\n```\n"+repeated+"\n**Unsafe** \x1b]8;;https://example.invalid\a \u202e", transcriptAssistant)
	plain := strings.Join(layout.rows, "\n")
	for _, expected := range []string{"Résumé", "• Hello world a_b", "│ │ 🇦🇧", "code · go", `│     println("**literal**")`, `\x1b]8;;`, `\u202e`} {
		if !strings.Contains(plain, expected) {
			t.Errorf("plain transcript is missing %q:\n%s", expected, plain)
		}
	}
	if strings.ContainsAny(plain, "\x1b\a\u202e") || strings.Contains(plain, "###") {
		t.Fatalf("plain transcript exposed controls or heading markers: %q", plain)
	}
	if strings.Count(plain, family) != 14 || strings.Count(plain, "e\u0301") != 14 {
		t.Fatalf("a wrapped row split a display cluster: %q", plain)
	}
	for i, row := range layout.rows {
		if !utf8.ValidString(row) || cellWidth(row) > layout.width {
			t.Errorf("row %d exceeds its cell budget or has broken UTF-8: %q", i, row)
		}
		styled := layout.styledRow(i, false)
		if styled == "" {
			continue
		}
		if !strings.HasSuffix(styled, "\x1b[0m") || strings.Contains(styled, "\x1b]8") {
			t.Errorf("invalid terminal styling: %q", styled)
		}
		if strings.Contains(row, "🇦🇧") && !strings.Contains(styled, "🇦🇧") {
			t.Error("an ANSI boundary split the flag cluster")
		}
		if strings.Contains(row, "Hello world") && !(strings.Contains(styled, "\x1b[3mHello") && strings.Contains(styled, "\x1b[1mworld") && strings.Contains(styled, "\x1b[22;36ma_b")) {
			t.Errorf("inline emphasis and code did not get their own styles: %q", styled)
		}
	}
}

func TestChatMarkdownStreamingEqualsRestoredTranscript(t *testing.T) {
	const answer = "# Results\r\nA **bold** value for 東京.\r\n\n| **Label** | Value |\n| :--- | ---: |\n| a\\|b | `1.2` |\n| next | a longer value that wraps into multiple lines |\n\n~~~sh\n  # not a heading\n````\n~~~\n\n> Final *note*"
	prompt := strings.Repeat("Original conversation\n", 28)
	a := console{height: 18, width: 48}
	a.chat.messages = []string{prompt}
	a.openChat()
	a.scroll = 1
	for i := 1; i <= len(answer); i++ {
		a.chat.partial = answer[:i]
		a.transcript()
		if a.scroll != 1 {
			t.Fatalf("append at byte %d moved the reader to %d", i, a.scroll)
		}
	}
	var loaded console
	loaded.height, loaded.width = a.height, a.width
	loaded.chat.messages = []string{prompt, answer}
	loaded.openChat()
	bodyStart := a.chatLayout.blocks[0].end + 1 // skip the provisional role label
	if !slices.Equal(a.rows[bodyStart:], loaded.rows[bodyStart:]) {
		t.Fatalf("streamed body differs from restored body:\n%s\nwant:\n%s", strings.Join(a.rows[bodyStart:], "\n"), strings.Join(loaded.rows[bodyStart:], "\n"))
	}
	if body := strings.Join(a.rows[bodyStart:], "\n"); !strings.Contains(body, "a|b") || !strings.Contains(body, "─┼─") || strings.Contains(body, ":---") || !strings.Contains(body, "│ ````") {
		t.Errorf("table or fence boundaries rendered incorrectly:\n%s", body)
	}
	a.chat.messages = append(a.chat.messages, answer)
	a.chat.partial = ""
	a.transcript()
	if a.scroll != 1 || !slices.Equal(a.rows, loaded.rows) || !slices.Equal(a.chatLayout.styles, loaded.chatLayout.styles) {
		t.Fatal("settling the streamed answer changed the reader's position or transcript")
	}
	for i := range a.rows {
		if got, want := a.chatLayout.styledRow(i, true), loaded.chatLayout.styledRow(i, true); got != want {
			t.Errorf("styled row %d changed on restore: %q, want %q", i, got, want)
		}
	}
}

func TestChatMarkdownNarrowTableRetainsEveryField(t *testing.T) {
	layout := transcriptLayout{width: 43}
	layout.message("Assistant", "| A | B | C | D | E | F | G |\n| --- | --- | --- | --- | --- | --- | --- |\n| 値A | 値B | 値C | 値D | 値E | 値F | 値G |", transcriptAssistant)
	plain := strings.Join(layout.rows, "\n")
	for _, column := range "ABCDEFG" {
		if !strings.Contains(plain, "値"+string(column)) {
			t.Errorf("narrow table lost column %c: %q", column, plain)
		}
	}
	if !strings.Contains(plain, "7. G") || !strings.Contains(plain, "7. 値G") || strings.Contains(plain, "---") {
		t.Fatalf("the narrow table lost field labels or exposed delimiter markup:\n%s", plain)
	}
	for _, row := range layout.rows {
		if cellWidth(row) > layout.width {
			t.Fatalf("narrow table exceeded its width: %q", row)
		}
	}
}

func TestChatMarkdownRevisedStreamDropsPreviousStyling(t *testing.T) {
	a := console{height: 18, width: 48}
	a.chat.messages = []string{"Prompt"}
	a.chat.partial = "A **draft**\n```\nold code"
	a.openChat()
	body := a.chatLayout.blocks[0].end + 1
	a.chatLayout.inlinePaint = make([]transcriptPaint, 10)
	if got := a.chatLayout.styledRow(body, false); !strings.Contains(got, "draft") {
		t.Fatalf("draft style wasn't visible: %q", got)
	}
	a.chat.partial = "A *revision*\nnew prose"
	a.transcript()
	if got := a.chatLayout.styledRow(body, false); !strings.Contains(got, "\x1b[3mrevision") || strings.Contains(got, "draft") {
		t.Fatalf("replaced tail kept the old ANSI styling: %q", got)
	}
	if got := a.rows[body+1]; strings.TrimSpace(got) != "new prose" {
		t.Fatalf("the discarded open fence styled new prose as code: %q", got)
	}
}

func TestChatMarkdownResizeMatchesFreshLayout(t *testing.T) {
	a := console{height: 20, width: 100}
	a.chat.messages = []string{
		"Stable **prefix** for 東京",
		strings.Repeat("long output 界 ", 12),
		"Show seven fields",
		"| A | B | C | D | E | F | G |\n| --- | --- | --- | --- | --- | --- | --- |\n| 1 | 2 | 3 | 4 | 5 | 6 | 7 |",
		"Run this example",
	}
	a.chat.partial = "```go\n" + strings.Repeat("x", 64)
	a.openChat()
	for _, width := range []int{48, 100, 72} {
		a.width = width
		a.transcript()

		restored := console{height: a.height, width: width}
		restored.chat.messages, restored.chat.partial = a.chat.messages, a.chat.partial
		restored.openChat()
		if !slices.Equal(a.rows, restored.rows) || !slices.Equal(a.chatLayout.styles, restored.chatLayout.styles) {
			t.Fatalf("resized to %d columns: transcript differs from its fresh layout", width)
		}
		for i := range a.rows {
			got, want := a.chatLayout.styledRow(i, false), restored.chatLayout.styledRow(i, false)
			if got != want {
				t.Fatalf("resized to %d columns: inline styles at row %d are %q, want %q", width, i, got, want)
			}
		}
	}
}
