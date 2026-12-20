package tui

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

var help = []string{
	"RUNS AND WORKFLOWS", "j/k or arrows    Move selection or scroll", "Enter            Open run or choose workflow", "/                Filter by name, status or run ID", "n                New run; enter JSON or leave empty for {}", "Esc              Dismiss / clear filter / return to runs", "r                Refresh; return to live history", "q                Quit without stopping server work", "", "RUN INSPECTOR", "Tab / Shift-Tab  Next / previous task", "[ / ]            Earlier / later event page", "PgUp / PgDn      Scroll one screen", "g / G            First / last line", "c                Cancel selected task and its children", "a / x            Approve or accept / reject", "e                Edit effect body for re-review", "m                Discover accounts, then review model access", "v                Return draft or proposal with feedback", "s                Supply signal name, key and JSON value", "y / u            Resolve as applied / not applied after checking receiver", "", "SAFETY", "Review the exact target and data. Scroll with arrows or Space, then type the requested word and press Enter. Esc discards the review. Ctrl-U clears input. Pasted text cannot confirm actions.", "Quoted text uses ASCII escapes. The terminal never interprets provider control sequences. Closing a pending command does not undo it. Check run history before trying again.",
	"f                Open a pending chat search review",
}

// Approval and operations surfaces show ASCII-escaped text. Only the ordinary
// chat transcript and composer use the Unicode display path.
func printable(s string) string {
	for i := range len(s) {
		if s[i] < ' ' || s[i] > '~' {
			q := quote(s)
			return q[1 : len(q)-1]
		}
	}
	return s
}
func fit(s string, n int) string {
	if len(s) <= n {
		return s
	}
	text, _ := fitCells(s, n)
	return text
}

func fitCells(s string, n int) (string, int) {
	if n <= 0 {
		return "", 0
	}
	end, width := measureCells(s, n)
	if end == len(s) || n <= 3 {
		return s[:end], width
	}
	end, width = measureCells(s, n-3)
	return s[:end] + "...", width + 3
}

func align(left, right string, n int) string {
	rightWidth := cellWidth(right)
	if rightWidth+4 >= n {
		return fit(left, n)
	}
	left, leftWidth := fitCells(left, n-rightWidth-2)
	return left + strings.Repeat(" ", n-leftWidth-rightWidth) + right
}
func (a *console) room() int {
	if a.screen == "chat" && a.layer == "" {
		return max(1, a.height-5-a.composerHeight())
	}
	return max(1, a.height-6)
}
func (a *console) maxScroll() int { return max(0, len(a.rows)-a.room()) }

func (a *console) detail() []string {
	v, t := &a.view, a.selected()
	lines := []string{fmt.Sprintf("TASK %d/%d    %s   /   %s", a.task+1, len(v.Tasks), t.StepID, t.Phase), "Run   " + v.ID}
	if t.ID != v.ID {
		lines = append(lines, "Task  "+t.ID)
	}
	if !v.ExecutionDeadline.IsZero() {
		lines = append(lines, "Deadline  "+v.ExecutionDeadline.Format(time.RFC3339))
	}
	if v.ModelAttemptsRemaining != nil {
		lines = append(lines, fmt.Sprintf("Model attempts left  %d", *v.ModelAttemptsRemaining))
	}
	if v.OutputTokensRemaining != nil {
		lines = append(lines, fmt.Sprintf("Output tokens left   %d", *v.OutputTokensRemaining))
	}
	if t.Approval != nil {
		lines = append(lines, "", "APPROVAL    "+strconv.Itoa(t.Approval.ApprovalSeq), quote(t.Approval.Prompt))
	}
	if r := t.Review; r != nil {
		lines = append(lines, "", "REVIEW    "+r.Action, r.Target.URL, quote(r.Body))
	}
	if m := t.Model; m != nil {
		lines = append(lines, "", "MODEL    "+m.Account+" / "+m.Model)
		if m.Warning != "" {
			lines = append(lines, quote(m.Warning))
		}
		if p := m.Agent; p != nil {
			lines = append(lines, fmt.Sprintf("Turn %d/%d    %s", p.Turn, p.MaxTurns, strings.Join(p.Tools, ", ")))
			if p.Proposal != nil {
				lines = append(lines, encoded(p.Proposal))
			}
			if p.Draft != "" {
				lines = append(lines, quote(p.Draft))
			}
			if p.Find != nil && t.Phase == "find" {
				lines = append(lines, "LOCAL SEARCH REVIEW    f open", "Call  "+quote(p.Find.CallID), "Input  "+quote(p.Find.Input))
			}
		}
		if t.Phase == "model" {
			lines = append(lines, "Before policy redaction: "+quote(m.Prompt))
		}
	}
	if len(t.ToolCalls) != 0 {
		lines = append(lines, "", "COMMITTED TOOL CALLS")
		for _, call := range t.ToolCalls {
			if call.Tool == "find_path" {
				lines = append(lines, "Local search  "+privateFindStatus(call.Result)+"  /  Call "+quote(call.CallID))
				continue
			}
			lines = append(lines, "Tool  "+quote(call.Tool)+"   Call  "+quote(call.CallID), "Input  "+quote(call.Input), "Result  "+quote(call.Result))
		}
	}
	if t.Effect != nil {
		lines = append(lines, "", "EXTERNAL WRITE", encoded(t.Effect))
	}
	if t.Until != "" {
		lines = append(lines, "Waiting until  "+t.Until)
	}
	if t.Output != nil {
		lines = append(lines, "", "OUTPUT", quote(*t.Output))
	}
	if len(v.Events) > 0 {
		lines = append(lines, "", fmt.Sprintf("JOURNAL    %d-%d of %d", v.Events[0].Seq, v.Events[len(v.Events)-1].Seq, v.LastSeq))
	}
	for _, event := range v.Events {
		var p struct {
			Kind     string `json:"kind"`
			Task     string `json:"taskId"`
			Error    string `json:"error"`
			Decision string `json:"decision"`
			From     struct {
				Step string `json:"stepId"`
			} `json:"from"`
			Wait struct {
				Name string `json:"name"`
				Key  string `json:"key"`
			} `json:"wait"`
		}
		json.Unmarshal(event.Payload, &p)
		kind := event.Type
		if kind == "task.transition" && p.Kind != "" {
			kind = p.Kind
		}
		detail := p.From.Step
		if p.Task != "" && p.Task != v.ID {
			detail = p.Task + " / " + detail
		}
		if p.Decision != "" {
			detail += "  " + p.Decision
		}
		if p.Wait.Name != "" {
			detail += "  " + p.Wait.Name + " " + p.Wait.Key
		}
		lines = append(lines, fmt.Sprintf("%4d   %-22s %s", event.Seq, kind, detail))
		if p.Error != "" {
			lines = append(lines, "       "+quote(p.Error))
		}
	}
	if len(a.plugins.live) != 0 {
		lines = append(lines, "", "INSPECTOR CARDS    p manage")
		lines = appendWidgets(lines, a.plugins.live)
	}
	return lines
}

// Reflow only on a new page, focus change, overlay transition or resize.
func (a *console) rebuild() {
	if a.screen == "chat" && a.layer == "" {
		a.transcript()
		return
	}
	if a.rowsAreChat {
		// Generic overlays must not reuse the cached transcript's backing array.
		a.rows, a.rowsAreChat = nil, false
	}
	if a.layer == "help" {
		a.lines = help
	} else if a.screen == "detail" && a.layer == "" {
		a.lines = a.detail()
	}
	a.rows = a.rows[:0]
	n := max(43, a.width-5)
	for _, s := range a.lines {
		s = printable(s)
		for len(s) > n {
			a.rows = append(a.rows, s[:n])
			s = s[n:]
		}
		a.rows = append(a.rows, s)
	}
	a.scroll = min(a.scroll, a.maxScroll())
}

func (a *console) hints() string {
	if a.busy() {
		if a.pending.command != nil {
			return "q detach   /   server work may continue"
		}
		return "Esc abort   q quit"
	}
	switch a.layer {
	case "help":
		return "j/k scroll    Esc close"
	case "confirm":
		return "Space scroll    Enter confirm    Esc discard"
	case "filter":
		return "Enter apply    Esc clear"
	case "":
	default:
		return "Enter review    Ctrl-U clear    Esc back"
	}
	if a.screen == "runs" {
		return "Esc chat   n new   p plugins   Enter open   / filter   r refresh   ? help   q quit"
	}
	if a.screen == "plans" {
		return "Enter choose   / filter   Esc back   ? help"
	}
	t := a.selected()
	var cmd string
	switch t.Phase {
	case "approval", "review", "answer", "workspace":
		cmd = "a approve   x reject   "
		if t.Phase == "answer" {
			cmd = "a accept   x reject   "
		}
		if t.Review != nil && t.Review.AllowEdit {
			cmd += "e edit   "
		}
		if t.Phase == "workspace" || t.Phase == "answer" {
			cmd += "v revise   "
		}
	case "model":
		cmd = "m discover models   "
	case "find":
		cmd = "f review search   "
	case "signal":
		cmd = "s signal   "
	case "reconcile":
		cmd = "y applied   u not applied   "
	}
	if a.live() && t.Phase != "done" {
		cmd += "c cancel   "
	}
	if len(a.view.Tasks) > 1 {
		cmd += "Tab task   "
	}
	return cmd + "Esc back   ? help   p plugins   [ ] events   q quit"
}

func (a *console) title() (string, string) {
	if a.layer == "help" {
		return "Keyboard guide", "HELP"
	}
	if a.layer == "confirm" {
		return "Review  /  " + a.action.verb, "NOT SENT"
	}
	if a.screen == "detail" {
		return a.view.PlanID, strings.ToUpper(a.view.Status)
	}
	name := "Run history"
	if a.screen == "plans" {
		name = "New run  /  Choose workflow"
	}
	if a.filter != "" {
		name += "  /  " + printable(a.filter)
	}
	if len(a.matches) == 1 {
		return name, "1 MATCH"
	}
	return name, fmt.Sprintf("%d MATCHES", len(a.matches))
}

func (a *console) dock() string {
	if a.busy() {
		if cmd := a.pending.command; cmd != nil {
			return "Sending  " + cmd.id
		}
		return "Loading " + a.pending.kind + "..."
	}
	if a.notice != "" {
		return a.notice
	}
	var prompt string
	switch a.layer {
	case "filter":
		prompt = "Search"
	case "start":
		prompt = "Input JSON (default {})"
	case "edit":
		prompt = "Replacement JSON"
	case "value":
		prompt = "Signal JSON"
	case "signal":
		prompt = "Signal name and key"
	case "revise":
		prompt = "Feedback"
	case "confirm":
		if a.scroll < a.maxScroll() {
			return "Review all lines before confirming"
		}
		prompt = "Type " + a.action.verb
	default:
		if a.screen == "detail" || a.layer == "help" {
			state := ""
			if a.history {
				state = "   History paused / r live"
			} else if a.pending.kind == "watch" {
				state = "   Live"
			}
			return fmt.Sprintf("Lines %d-%d / %d%s", a.scroll+1, min(len(a.rows), a.scroll+a.room()), len(a.rows), state)
		}
		return "j/k move    PgUp/PgDn page"
	}
	text := printable(a.input)
	if n := max(3, a.width-len(prompt)-10); len(text) > n {
		text = "..." + text[len(text)-n+3:]
	}
	return prompt + " > " + text + "_"
}

type paintedRow struct {
	text, style, line string
	mode              paintMode
	theme             paintTheme
}

type renderer struct {
	editorLayout  draftLayout
	chatLayout    transcriptLayout
	chatRoom      int
	executionOpen bool
	rowsAreChat   bool
	masthead      chatMasthead

	painted   []paintedRow
	bodyPaint []paintedRow
	nextFrame []string
	padding   string
	divider   string
	patch     []byte
}

func (a *console) rule(n int) string {
	if len(a.divider) != n {
		a.divider = strings.Repeat("-", n)
	}
	return a.divider
}

func (a *console) frame() []string {
	return slices.Clone(a.renderFrame())
}

func (a *console) renderFrame() []string {
	a.caret, a.caretRow = 0, 0
	if cap(a.nextFrame) < a.height {
		a.nextFrame = make([]string, a.height)
	}
	frame := a.nextFrame[:a.height]
	clear(frame)
	if a.width < 48 || a.height < 10 {
		if a.height > 0 {
			frame[0] = fit("Resize to 48x10 or larger / q quit", a.width-1)
		}
		return frame
	}
	n := a.width - 5
	if len(a.padding) != n {
		a.padding = strings.Repeat(" ", n)
		clear(a.painted)
		clear(a.bodyPaint)
	}
	if len(a.painted) != a.height {
		a.painted = make([]paintedRow, a.height)
	}
	theme := paintColor
	if a.plain || a.omtStyle.theme == "plain" {
		theme = paintPlain
	} else if a.omtStyle.theme == "amber" {
		theme = paintAmber
	}
	set := func(i int, s, style string) {
		frame[i] = a.painted[i].paint(s, style, a.padding, paintASCII, theme)
	}
	if a.layer == "plugins" || a.layer == "provider" {
		a.drawTools(set, n)
		return frame
	}
	if a.screen == "chat" {
		setComposer := func(i int, s, style string) {
			frame[i] = a.painted[i].paint(s, style, a.padding, paintUnicode, theme)
		}
		setTranscript := func(i, row int) {
			// Two viewportfuls cover normal step/page scrolling without tying the
			// paint cache to conversation length.
			if len(a.bodyPaint) != 2*a.height {
				a.bodyPaint = make([]paintedRow, 2*a.height)
			}
			cached := &a.bodyPaint[row%len(a.bodyPaint)]
			if theme != paintPlain {
				if styled := a.chatLayout.styledRow(row, theme == paintAmber); styled != "" {
					frame[i] = cached.paint(styled, "", a.padding, paintTrusted, theme)
					return
				}
			}
			style := transcriptStyles[a.chatLayout.styles[row]]
			frame[i] = cached.paint(a.rows[row], style, a.padding, paintUnicode, theme)
		}
		a.drawChat(set, setComposer, setTranscript, n)
		// Only the fixed, validated OpenAI authorization URL may become a
		// terminal hyperlink. Neither model output nor account labels reach it.
		if a.layer == "browser" && !a.plain && a.omtStyle.theme != "plain" {
			frame[a.height-2] = "  \x1b]8;;" + a.chat.link + "\x1b\\\x1b[4;36mOpen auth.openai.com\x1b[0m\x1b]8;;\x1b\\"
		}
		return frame
	}
	title, status := a.title()
	set(0, align("TUKTUK   /   OPERATIONS", "LOCAL   v1", n), "1;7")
	set(1, align(printable(title), printable(status), n), "1;36")
	set(2, a.rule(n), "2")
	if a.layer != "" && a.layer != "filter" && a.layer != "help" && a.layer != "confirm" {
		if a.layer == "start" {
			set(4, "Workflow   "+a.plans[a.matches[a.index]], "1")
		} else {
			set(4, "Task   "+a.selected().StepID, "1")
		}
		set(5, "Enter data below. Review before sending.", "")
	} else if a.screen == "detail" || a.layer == "help" || a.layer == "confirm" {
		for i, s := range a.rows[a.scroll:min(len(a.rows), a.scroll+a.room())] {
			style := ""
			if i+a.scroll == 0 || strings.HasPrefix(s, "JOURNAL    ") {
				style = "1"
			}
			set(3+i, s, style)
		}
	} else {
		if len(a.matches) == 0 && !a.busy() {
			msg := "No matches. Press / to search."
			if a.filter == "" {
				msg = "No runs yet. Press n to choose a workflow."
				if a.screen == "plans" {
					msg = "No valid workflows in this home."
				}
			}
			set(4, msg, "")
		}
		first := max(0, min(a.index-a.room()/2, len(a.matches)-a.room()))
		for i, idx := range a.matches[first:min(len(a.matches), first+a.room())] {
			var line string
			if a.screen == "plans" {
				line = a.plans[idx]
			} else {
				r := a.runs[idx]
				when := r.Created.Local().Format("Jan 02 15:04") + "   "
				if n < 65 {
					when = ""
				}
				line = align(when+printable(r.PlanID), printable(fmt.Sprintf("%-10s  %.8s", r.Status, r.ID)), n-2)
			}
			if first+i == a.index {
				set(3+i, "> "+line, "1;7;36")
			} else {
				set(3+i, "  "+line, "")
			}
		}
	}
	set(a.height-3, a.rule(n), "2")
	set(a.height-2, a.dock(), "1;33")
	set(a.height-1, a.hints(), "1")
	return frame
}

func (a *console) draw(out io.Writer) error {
	frame := a.renderFrame()
	patch := a.patch[:0]
	if a.previous == nil {
		patch = append(patch, "\x1b[2J"...)
	}
	lastTouched := -2
	for i, line := range frame {
		if line == "" && i < len(a.painted) {
			a.painted[i] = paintedRow{}
		}
		var old string
		if i < len(a.previous) {
			old = a.previous[i]
		}
		if line == old {
			continue
		}
		if i == lastTouched+1 {
			patch = append(patch, "\x1b[E"...)
		} else {
			patch = append(patch, "\x1b["...)
			patch = strconv.AppendInt(patch, int64(i+1), 10)
			patch = append(patch, ";1H"...)
		}
		patch = append(patch, line...)
		if old != "" {
			patch = append(patch, "\x1b[K"...)
		}
		lastTouched = i
	}
	if a.caret != 0 {
		if a.caretRow == 0 {
			a.caretRow = a.height - 1
		}
		if len(patch) != 0 || a.lastCaret != a.caret || a.lastCaretRow != a.caretRow {
			patch = append(patch, "\x1b["...)
			patch = strconv.AppendInt(patch, int64(a.caretRow), 10)
			patch = append(patch, ';')
			patch = strconv.AppendInt(patch, int64(a.caret), 10)
			patch = append(patch, "H\x1b[?25h"...)
		}
	} else if a.lastCaret != 0 {
		patch = append(patch, "\x1b[?25l"...)
	}
	a.lastCaret, a.lastCaretRow = a.caret, a.caretRow
	a.nextFrame, a.previous = a.previous, frame
	if cap(a.nextFrame) < len(frame) {
		a.nextFrame = make([]string, len(frame))
	}
	a.patch = patch
	if len(patch) == 0 {
		return nil
	}
	_, err := out.Write(patch)
	return err
}
