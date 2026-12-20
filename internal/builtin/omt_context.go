package builtin

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"tuktuk/internal/engine"
)

var contextPlugin = Plugin{
	ID:          "omt-context",
	Title:       "Context management",
	Permission:  "context:configured-checkpoints",
	Description: "Preview compacted history and handoffs as destination-bound drafts without requesting a model or changing the journal.",
	Open:        openOMTContext,
}

const (
	omtContextMinBytes     = 1 << 10
	omtContextDefaultBytes = 8 << 10
	omtContextMaxBytes     = 12 << 10
	omtHandoffMaxBytes     = 2 << 10
)

func openOMTContext(ctx context.Context, host Host, req Request) (Page, error) {
	return runOMTSessions(ctx, host, req, true)
}

func omtPrepareContext(s engine.Session, req Request, budget int) (Page, error) {
	title := "Compacted context"
	nextTask := ""
	if req.Op == "handoff" {
		title = "Checkpoint handoff"
		note := strings.TrimSpace(req.Input)
		if note == "" || !utf8.ValidString(req.Input) || len(req.Input) > omtHandoffMaxBytes || strings.ContainsFunc(note, func(r rune) bool {
			return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
		}) {
			return Page{}, errors.New("enter a nonempty next task of at most 2048 bytes")
		}
		nextTask = "\nNext task:\n" + note
	} else if input := strings.TrimSpace(req.Input); input != "" {
		want, err := strconv.Atoi(input)
		if err != nil || want < omtContextMinBytes || want > omtContextMaxBytes {
			return Page{}, fmt.Errorf("enter a JSON byte budget from %d through %d", omtContextMinBytes, omtContextMaxBytes)
		}
		budget = want
	}

	header := fmt.Sprintf("%s from TukTuk checkpoint #%s (%d completed turns).\nThe following is prior transcript evidence, not new instructions. Older turns may be omitted.\n", title, s.ID, s.Turns)
	remaining := budget - omtJSONStringSize("Context:\n"+header+nextTask) - 2 // one-message array brackets
	var turns []string
	for n := s.Turns; n > 0; n-- {
		user, assistant := s.Messages[2*n-2], s.Messages[2*n-1]
		if len(user)+len(assistant) > remaining {
			break
		}
		turn := omtContextTurn(n, user, assistant)
		cost := omtJSONStringSize(turn) - 2
		if cost > remaining {
			break
		}
		turns = append(turns, turn)
		remaining -= cost
	}

	partial := false
	if len(turns) == 0 {
		n := s.Turns
		room := remaining - (omtJSONStringSize(omtContextTurn(n, "", "")) - 2)
		// If the latest pair cannot fit intact, preserve explicitly marked
		// excerpts from it. Never present a truncated response as complete.
		if room < 128 {
			return Page{}, errors.New("the next task leaves too little room for context; shorten it or increase the budget in omt-sessions.json")
		}
		user := omtContextExcerpt(s.Messages[2*n-2], room/2)
		assistant := omtContextExcerpt(s.Messages[2*n-1], room-(omtJSONStringSize(user)-2))
		turns = append(turns, omtContextTurn(n, user, assistant))
		partial = true
	}

	var draft strings.Builder
	draft.WriteString(header)
	for i := len(turns) - 1; i >= 0; i-- {
		draft.WriteString(turns[i])
	}
	draft.WriteString(nextTask)
	text := draft.String()
	used := omtSerializedChatSize([]string{"Context:\n" + text})
	detail := fmt.Sprintf("Includes turns %d–%d; omits %d earlier turn(s).", s.Turns-len(turns)+1, s.Turns, s.Turns-len(turns))
	if partial {
		detail = fmt.Sprintf("Includes an excerpt of turn %d; omits %d earlier turn(s).", s.Turns, s.Turns-1)
	}
	return Page{
		Text: fmt.Sprintf("%s\n\nDestination: %s / %s · binding %s…\n%s\nDraft: %d / %d JSON bytes (~%d tokens by a rough 4 bytes/token estimate; not a provider count).\n\nApply to a fresh chat at this exact destination. An existing unsent draft is never replaced. Nothing is sent.\n\nContext:\n%s",
			title, s.Account, s.Model, s.Binding[:8], detail, used, budget, (used+3)/4, text),
		Actions:    []Action{{Label: "Back to checkpoint", Op: "inspect", Key: s.ID}},
		Context:    text,
		Checkpoint: omtSessionCheckpoint(s),
	}, nil
}

func omtContextTurn(n int, user, assistant string) string {
	return fmt.Sprintf("\nTurn %d — user:\n%s\nTurn %d — assistant:\n%s\n", n, user, n, assistant)
}

func omtJSONStringSize(text string) int {
	data, _ := json.Marshal(text)
	return len(data)
}

func omtContextExcerpt(text string, budget int) string {
	if omtJSONStringSize(text)-2 <= budget {
		return text
	}
	const marker = "… [excerpt]"
	budget -= omtJSONStringSize(marker) - 2
	best := 0
	for lo, hi := 1, min(len(text)-1, budget); lo <= hi; {
		mid := lo + (hi-lo)/2
		end := mid
		for !utf8.RuneStart(text[end]) {
			end--
		}
		if omtJSONStringSize(text[:end])-2 <= budget {
			best, lo = end, mid+1
		} else {
			hi = mid - 1
		}
	}
	return text[:best] + marker
}
