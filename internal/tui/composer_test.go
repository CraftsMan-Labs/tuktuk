package tui

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"

	"tuktuk/internal/model"
)

func TestMultilineComposerPreservesDraftAndTerminalCaret(t *testing.T) {
	a := console{height: 12, width: 48, plain: true}
	a.chat.messages = []string{"Saved question", "Saved answer"}
	a.openChat()
	a.handle(key{name: "paste", text: "one\r\nβeta\nthree"})
	a.handle(key{name: "home"})
	a.handle(key{name: "up"})
	a.handle(key{name: "delete"})
	a.handle(key{name: "paste", text: "\\\u202e"})

	var out bytes.Buffer
	if err := a.draw(&out); err != nil {
		t.Fatal(err)
	}
	if a.busy() || a.chat.draft != "one\n\\\u202eeta\nthree" || !strings.Contains(out.String(), `> \\u202eeta`) {
		t.Fatalf("paste/edit corrupt or executed: %q, %q", a.chat.draft, out.String())
	}
	if !strings.HasSuffix(out.String(), "\x1b[10;12H\x1b[?25h") {
		t.Fatalf("caret not positioned after escaped draft on its own row: %q", out.String())
	}
	out.Reset()
	if err := a.draw(&out); err != nil || out.Len() != 0 {
		t.Fatalf("unchanged editor wrote %q, err=%v", out.String(), err)
	}

	a.handle(key{name: "newline"})
	cursor := a.chat.cursor
	a.width, a.height = 45, 8
	a.rebuild()
	if frame := strings.Join(a.frame(), "\n"); !strings.Contains(frame, "Resize to 48x10") || strings.Contains(frame, "eta") {
		t.Fatalf("tiny terminal rendered the full composer: %q", frame)
	}
	a.width, a.height = 62, 19
	a.rebuild()
	a.showModels([]model.Account{
		{Account: "work", Models: []string{"demo"}, Mode: "local", Status: "ready", Binding: strings.Repeat("a", 64)},
	})
	if frame := strings.Join(a.frame(), "\n"); !strings.Contains(frame, "demo") {
		t.Fatalf("model picker did not open: %q", frame)
	}
	a.handle(key{name: "esc"})
	frame := strings.Join(a.frame(), "\n")
	if a.busy() || a.chat.cursor != cursor || !strings.Contains(frame, "> eta") ||
		!strings.Contains(frame, "| three") || !strings.Contains(frame, "Saved answer") {
		t.Fatalf("newline or resize lost the caret or draft: %q", frame)
	}
}

func TestComposerHistoryRestoresUnsentDraft(t *testing.T) {
	a := console{height: 24, width: 80, plain: true}
	a.openChat()
	a.chat.draft = "Earlier\nmessage"
	a.chat.rememberDraft()
	a.handle(key{name: "\x15"})
	a.handle(key{name: "paste", text: "Unsent\nnext line"})
	a.handle(key{name: "home"})
	cursor := a.chat.cursor
	a.handle(key{name: "history-up"})
	a.handle(key{name: "backspace"})
	if !strings.Contains(strings.Join(a.frame(), "\n"), "> messag") {
		t.Fatal("history entry was not editable")
	}
	a.handle(key{name: "history-down"})
	if a.chat.draft != "Unsent\nnext line" || a.chat.cursor != cursor || a.busy() {
		t.Fatal("leaving history lost the unsent draft, moved its caret, or submitted")
	}
	a.handle(key{name: "history-up"})
	if a.chat.draft != "Earlier\nmessage" {
		t.Fatal("editing a recalled entry overwrote history")
	}
}

func TestLiveTranscriptAnchorsScrollAndShowsActualExecution(t *testing.T) {
	a := console{height: 22, width: 80, plain: true}
	a.chat.messages = []string{strings.Repeat("previous line\n", 44), "recorded"}
	a.openChat()
	a.handle(key{name: "wheel-up"})
	anchor := a.scroll
	if anchor == a.maxScroll() {
		t.Fatal("wheel did not move the transcript")
	}
	a.chat.runID = "6f30fe67b935b63b801a21a2dc19e354"
	a.chat.partial = "## Working\n- A list\n> A quote\n```sh\n  echo \x1b]52;malicious\a \u202e\n```"
	a.transcript()
	if a.scroll != anchor {
		t.Fatal("a provisional update scrolled the user away from earlier context")
	}
	a.handle(key{name: "\x07"})
	frame := strings.Join(a.frame(), "\n")
	for _, text := range []string{"streaming (not saved)", "# Working", "- A list", "> A quote", "[code: sh]", `\x1b]52;malicious\a \u202e`, a.chat.runID} {
		if !strings.Contains(frame, text) {
			t.Errorf("transcript omitted %q from %q", text, frame)
		}
	}
	if strings.ContainsAny(frame, "\x1b\u202e") || len(a.chat.messages) != 2 || a.chat.messages[1] != "recorded" || a.busy() {
		t.Fatal("unsafe transcript rendering or provisional output entered history")
	}
	a.handle(key{name: "\x07"})
	if strings.Contains(strings.Join(a.frame(), "\n"), a.chat.runID) {
		t.Fatal("closing execution details left the run ID visible")
	}

	// Reflowing another sheet must not overwrite cached confirmed rows.
	a.layer, a.lines = "setup", []string{"other screen"}
	a.rebuild()
	a.openChat()
	a.handle(key{name: "scroll-top"})
	frame = strings.Join(a.frame(), "\n")
	if !strings.Contains(frame, "previous line") || strings.Contains(frame, "other screen") {
		t.Fatalf("overlay corrupted the cached transcript: %q", frame)
	}
}

func TestTerminalNewlinesAndMouseAreNeverSubmitKeys(t *testing.T) {
	in, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	defer w.Close()
	if _, err := w.WriteString("\n\x1b\r\x1b[13;2u\x1b[<0;4;9M\x1b[<64;4;9m\x1b[<64;4;9M\x1b[M !!\x1b[200~line 1\r\nline 2\x1b[201~\r"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	keys := make(chan key, 16)
	go readKeys(t.Context(), in, keys)
	var got []key
	for k := range keys {
		got = append(got, k)
	}
	want := []key{{name: "newline"}, {name: "newline"}, {name: "newline"}, {name: "wheel-up"}, {name: "paste", text: "line 1\r\nline 2"}, {name: "enter"}}
	if !slices.Equal(got, want) {
		t.Fatalf("terminal events: got %q, want %q", got, want)
	}
}

func TestComposerWrapsAndScrollsCaretIntoView(t *testing.T) {
	a := console{height: 10, width: 48, plain: true}
	a.openChat()
	a.handle(key{name: "paste", text: strings.Repeat("wrap ", 40) + "last"})
	frame := strings.Join(a.frame(), "\n")
	if !strings.Contains(frame, "last") || a.caretRow >= a.height || a.caret > a.width {
		t.Fatalf("long draft caret disappeared at minimum size (%d,%d): %q", a.caretRow, a.caret, frame)
	}
	a.handle(key{name: "home"})
	frame = strings.Join(a.frame(), "\n")
	if strings.Contains(frame, "last") || !strings.Contains(frame, "> wrap") {
		t.Fatalf("moving to start did not scroll the composer: %q", frame)
	}
}

func TestReadOnlyTranscriptStatusSurvivesTyping(t *testing.T) {
	a := console{height: 12, width: 48, plain: true}
	a.chat.target = destination{account: "work", name: "offline-model", binding: strings.Repeat("a", 64)}
	a.chat.messages = []string{"Saved question", "Saved answer"}
	a.openChat()
	a.notice = "Session loaded"
	a.handle(key{name: "paste", text: "unsent draft"})
	frame := strings.Join(a.frame(), "\n")
	if !strings.Contains(frame, "Read-only session") || !strings.Contains(frame, "Saved answer") ||
		!strings.Contains(frame, "unsent draft") || strings.Contains(frame, "Enter send") || a.busy() {
		t.Fatalf("resumed binding did not stay visibly read-only: %q", frame)
	}
}
