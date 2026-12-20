package builtin

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
)

var sessionsPlugin = Plugin{
	ID:          "omt-sessions",
	Title:       "Session history",
	Permission:  "sessions:configured-checkpoints",
	Description: "Browse explicitly scoped completed chats and prepare a resume, fork, or handoff on the original model account.",
	Open:        openOMTSessions,
}

const (
	omtSessionConfigFile = "omt-sessions.json"
	omtSessionPageSize   = 24
	omtSessionMaxOffset  = 9984
	omtSessionTurnPage   = 12
	omtSessionQueryLimit = 256
)

const omtSessionConfigHelp = `In TukTuk home, set up a private omt-sessions.json (chmod 600), for example:
{"accounts":{"lab":["demo"]},"context_bytes":8192}

List exact account and model IDs whose completed chats these two plugins may read. No accounts are accessible without this file. The optional context_bytes sets the initial 1–12 KiB draft budget for Context management. Neither plugin changes the journal or grants a model request.`

type omtSessionConfig struct {
	Accounts     map[string][]string `json:"accounts"`
	ContextBytes int                 `json:"context_bytes"`
}

func readOMTSessionConfig(root *os.Root) (omtSessionConfig, error) {
	var cfg omtSessionConfig
	data, err := home.ReadPrivateConfig(root, omtSessionConfigFile)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	badConfig := errors.New(`omt-sessions.json must be private (chmod 600) and contain exact account and model IDs, e.g. {"accounts":{"lab":["demo"]},"context_bytes":8192}; context_bytes must be 1024–12288 if set`)
	if err != nil || json.Unmarshal(data, &cfg, json.RejectUnknownMembers(true)) != nil || cfg.Accounts == nil || len(cfg.Accounts) > 64 {
		return omtSessionConfig{}, badConfig
	}
	for account, models := range cfg.Accounts {
		if !plan.ValidID(account) || len(models) == 0 || len(models) > 64 {
			return omtSessionConfig{}, badConfig
		}
		for _, name := range models {
			if !plan.ValidModelName(name) {
				return omtSessionConfig{}, badConfig
			}
		}
	}
	if cfg.ContextBytes == 0 {
		cfg.ContextBytes = omtContextDefaultBytes
	}
	if cfg.ContextBytes < omtContextMinBytes || cfg.ContextBytes > omtContextMaxBytes {
		return omtSessionConfig{}, badConfig
	}
	return cfg, nil
}

func (cfg omtSessionConfig) allows(s engine.SessionSummary) bool {
	return slices.Contains(cfg.Accounts[s.Account], s.Model)
}

func openOMTSessions(ctx context.Context, host Host, req Request) (Page, error) {
	return runOMTSessions(ctx, host, req, false)
}

func runOMTSessions(ctx context.Context, host Host, req Request, contextMode bool) (Page, error) {
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	cfg, err := readOMTSessionConfig(host.Root)
	if err != nil {
		return Page{}, err
	}
	if req.Op == "locate" {
		if req.Key != "" || !plan.ValidID(strings.TrimSpace(req.Input)) {
			return Page{}, ErrInvalid
		}
		req = Request{Op: "inspect", Key: strings.TrimSpace(req.Input)}
	}
	switch req.Op {
	case "open", "search", "history":
		offset, search, ok := omtSessionListArgs(req)
		if !ok {
			return Page{}, ErrInvalid
		}
		return omtSessionHistory(ctx, host.Engine, cfg, offset, search, contextMode, req.Op == "open")
	case "inspect", "turn", "resume", "fork", "compact", "handoff":
		id, opt, hasOpt := strings.Cut(req.Key, ":")
		if !plan.ValidID(id) || (req.Input != "" && req.Op != "compact" && req.Op != "handoff") ||
			(contextMode && (req.Op == "fork" || req.Op == "resume")) ||
			(!contextMode && req.Op == "compact") {
			return Page{}, ErrInvalid
		}
		var n int
		if hasOpt {
			if req.Op != "inspect" && req.Op != "turn" && req.Op != "fork" {
				return Page{}, ErrInvalid
			}
			n, err = strconv.Atoi(opt)
			if err != nil || n < 1 || n > plan.MaxModelPromptBytes {
				return Page{}, ErrInvalid
			}
		} else if req.Op == "turn" || req.Op == "fork" {
			return Page{}, ErrInvalid
		}
		s, err := omtSessionLoad(host.Engine, cfg, id)
		if err != nil {
			return Page{}, err
		}
		switch req.Op {
		case "inspect":
			return omtSessionInspect(s, n, cfg.ContextBytes, contextMode)
		case "turn":
			return omtSessionTurn(s, n, contextMode)
		case "resume":
			return omtSessionRestore(s, s.Turns, false)
		case "fork":
			return omtSessionRestore(s, n, true)
		default:
			return omtPrepareContext(s, req, cfg.ContextBytes)
		}
	default:
		return Page{}, ErrInvalid
	}
}

func omtSessionLoad(e *engine.Engine, cfg omtSessionConfig, id string) (engine.Session, error) {
	if e != nil && len(cfg.Accounts) != 0 {
		s, err := e.Session(id)
		if err == nil && cfg.allows(s.SessionSummary) && model.ValidBinding(s.Binding) && s.Turns > 0 && len(s.Messages) == 2*s.Turns {
			return s, nil
		}
	}
	return engine.Session{}, errors.New("no completed checkpoint available in the configured accounts")
}

func omtSessionListArgs(req Request) (offset int, search string, ok bool) {
	switch req.Op {
	case "open":
		return 0, "", req.Key == "" && req.Input == ""
	case "search":
		search = strings.TrimSpace(req.Input)
		return 0, search, req.Key == "" && len(req.Input) <= omtSessionQueryLimit && utf8.ValidString(req.Input)
	case "history":
		raw, search, _ := strings.Cut(req.Key, ":")
		n, err := strconv.Atoi(raw)
		return n, search, req.Input == "" && err == nil && n >= 0 && n <= omtSessionMaxOffset && n%omtSessionPageSize == 0 &&
			len(search) <= omtSessionQueryLimit && utf8.ValidString(search)
	default:
		return 0, "", false
	}
}

func omtSessionHistory(ctx context.Context, e *engine.Engine, cfg omtSessionConfig, offset int, search string, contextMode, help bool) (Page, error) {
	var text strings.Builder
	if contextMode {
		text.WriteString("Context management\nInspect a completed checkpoint, compact it into a bounded draft, or prepare a handoff with a next task. Both stay on the checkpoint’s exact model account and binding. No model summarizes or sends anything.\n")
	} else {
		text.WriteString("Session history\nBrowse completed checkpoints. Resume restores recorded turns; fork keeps only the selected prefix. Neither replays a request or changes the source.\n")
	}
	if help || len(cfg.Accounts) == 0 {
		text.WriteByte('\n')
		text.WriteString(omtSessionConfigHelp)
		text.WriteByte('\n')
	}
	if len(cfg.Accounts) == 0 {
		return Page{Text: text.String()}, nil
	}
	if e == nil {
		return Page{}, errors.New("session engine is unavailable")
	}

	page := Page{Actions: []Action{
		{Label: "Filter history", Op: "search", Prompt: "Match checkpoint ID, model, or transcript text (256 bytes max)"},
		{Label: "Open checkpoint by ID", Op: "locate", Prompt: "Completed checkpoint ID"},
	}}
	batch := e.Sessions("", offset, omtSessionPageSize)
	sessions := make([]engine.Session, 0, len(batch.Items))
	needle := strings.ToLower(search)
	for _, item := range batch.Items {
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		if !cfg.allows(item) {
			continue
		}
		s, err := omtSessionLoad(e, cfg, item.ID)
		if err == nil && omtSessionMatches(s, needle) {
			sessions = append(sessions, s)
		}
	}
	fmt.Fprintf(&text, "\nHistory page %d (newest checkpoints first across pages)", offset/omtSessionPageSize+1)
	if search != "" {
		fmt.Fprintf(&text, " · filter: %q", search)
	}
	text.WriteString("\nBranches are inferred from exact completed-turn prefixes on this page, not from run lineage.\n")
	if len(sessions) == 0 {
		text.WriteString("\nNo matching checkpoints on this page.\n")
	} else {
		omtWriteSessionTree(&text, &page, sessions)
	}
	if offset > 0 {
		page.Actions = append(page.Actions, Action{Label: "Previous history page", Op: "history", Key: fmt.Sprintf("%d:%s", offset-omtSessionPageSize, search)})
	}
	if batch.More && offset < omtSessionMaxOffset {
		page.Actions = append(page.Actions, Action{Label: "Next history page", Op: "history", Key: fmt.Sprintf("%d:%s", offset+omtSessionPageSize, search)})
	} else if batch.More {
		text.WriteString("Reached the history window limit; open an older checkpoint directly by ID.\n")
	}
	page.Text = text.String()
	return page, nil
}

func omtSessionMatches(s engine.Session, needle string) bool {
	if needle == "" {
		return true
	}
	for _, value := range [...]string{s.ID, s.Account, s.Model} {
		if strings.Contains(strings.ToLower(value), needle) {
			return true
		}
	}
	return slices.ContainsFunc(s.Messages, func(value string) bool { return strings.Contains(strings.ToLower(value), needle) })
}

func omtWriteSessionTree(text *strings.Builder, page *Page, sessions []engine.Session) {
	sameModel := func(a, b engine.Session) bool {
		return a.Account == b.Account && a.Model == b.Model && a.Binding == b.Binding
	}
	slices.SortFunc(sessions, func(a, b engine.Session) int {
		if group := cmp.Or(cmp.Compare(a.Account, b.Account), cmp.Compare(a.Model, b.Model), cmp.Compare(a.Binding, b.Binding)); group != 0 {
			return group
		}
		return cmp.Or(slices.Compare(a.Messages, b.Messages), b.Created.Compare(a.Created), cmp.Compare(a.ID, b.ID))
	})
	for i := 0; i < len(sessions); {
		s := sessions[i]
		end := i + 1
		for end < len(sessions) && sameModel(s, sessions[end]) {
			end++
		}
		fmt.Fprintf(text, "\n%s / %s · binding %s…\n", s.Account, s.Model, s.Binding[:8])
		omtWriteSessionGroup(text, page, sessions[i:end], 0, 0)
		i = end
	}
}

func omtWriteSessionGroup(text *strings.Builder, page *Page, sessions []engine.Session, depth, indent int) {
	first, last := sessions[0], sessions[len(sessions)-1]
	for depth < min(first.Turns, last.Turns) && omtSameSessionTurn(first, last, depth) {
		depth++
	}
	prefix := strings.Repeat("  ", min(indent, 8))
	i := 0
	for i < len(sessions) && sessions[i].Turns == depth {
		s := sessions[i]
		fmt.Fprintf(text, "%s- #%s · %d turns · %s · %s\n", prefix, s.ID, depth, s.Created.UTC().Format(time.RFC3339), s.Title)
		page.Actions = append(page.Actions, Action{Label: fmt.Sprintf("%s%s · %s", prefix, s.Title, s.ID), Op: "inspect", Key: s.ID})
		i++
	}
	if i == 0 && depth > 0 {
		fmt.Fprintf(text, "%s- Shared prefix: %d completed turns\n", prefix, depth)
	}
	if depth > 0 {
		indent++
	}
	for i < len(sessions) {
		end := i + 1
		for end < len(sessions) && omtSameSessionTurn(sessions[i], sessions[end], depth) {
			end++
		}
		omtWriteSessionGroup(text, page, sessions[i:end], depth+1, indent)
		i = end
	}
}

func omtSameSessionTurn(a, b engine.Session, depth int) bool {
	i := depth * 2
	return a.Messages[i] == b.Messages[i] && a.Messages[i+1] == b.Messages[i+1]
}

func omtSessionInspect(s engine.Session, offset, budget int, contextMode bool) (Page, error) {
	if offset%omtSessionTurnPage != 0 || offset >= s.Turns {
		return Page{}, ErrInvalid
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Checkpoint #%s\n%s / %s · binding %s…\n%s · %d completed turns\n%s\n", s.ID, s.Account, s.Model, s.Binding[:8], s.Created.UTC().Format(time.RFC3339), s.Turns, s.Title)
	history := omtSerializedChatSize(s.Messages)
	fmt.Fprintf(&text, "\nRecorded history: %d JSON bytes (~%d tokens by a rough 4 bytes/token estimate).\nA next request must fit %d JSON bytes: %d remain for the new message and its separator. The provider's token count can differ.\n",
		history, (history+3)/4, plan.MaxModelPromptBytes, max(0, plan.MaxModelPromptBytes-history))
	page := Page{Actions: []Action{
		{Label: "Back to history", Op: "open"},
		{Label: "Preview handoff", Op: "handoff", Key: s.ID, Prompt: "Next task for the handoff (2048 bytes max)"},
	}}
	if contextMode {
		fmt.Fprintf(&text, "Default context budget: %d JSON bytes. Compaction keeps recent recorded text and explicitly leaves out older turns.\n", budget)
		page.Actions = append(page.Actions, Action{Label: "Preview compacted draft", Op: "compact", Key: s.ID,
			Prompt: fmt.Sprintf("Draft budget in JSON bytes (%d–%d; leave empty for %d)", omtContextMinBytes, omtContextMaxBytes, budget)})
	} else if history+4 <= plan.MaxModelPromptBytes {
		page.Actions = append(page.Actions, Action{Label: "Preview exact resume", Op: "resume", Key: s.ID})
	} else {
		text.WriteString("This full checkpoint has no room for a new message. Fork an earlier turn or use Context management to compact it.\n")
	}
	for turn := s.Turns - offset; turn > max(0, s.Turns-offset-omtSessionTurnPage); turn-- {
		key := fmt.Sprintf("%s:%d", s.ID, turn)
		page.Actions = append(page.Actions, Action{Label: fmt.Sprintf("Turn %d · %s", turn, omtSessionExcerpt(strings.Join(strings.Fields(s.Messages[(turn-1)*2]), " "), 72)), Op: "turn", Key: key})
	}
	if offset > 0 {
		page.Actions = append(page.Actions, omtSessionTurnPageAction(s.ID, "Newer turns", offset-omtSessionTurnPage))
	}
	if offset+omtSessionTurnPage < s.Turns {
		page.Actions = append(page.Actions, omtSessionTurnPageAction(s.ID, "Older turns", offset+omtSessionTurnPage))
	}
	page.Text = text.String()
	return page, nil
}

func omtSessionTurnPageAction(id, label string, offset int) Action {
	a := Action{Label: label, Op: "inspect", Key: id}
	if offset > 0 {
		a.Key = fmt.Sprintf("%s:%d", id, offset)
	}
	return a
}

func omtSessionTurn(s engine.Session, turn int, contextMode bool) (Page, error) {
	if turn < 1 || turn > s.Turns {
		return Page{}, ErrInvalid
	}
	i := (turn - 1) * 2
	page := Page{
		Text: fmt.Sprintf("Checkpoint #%s · turn %d of %d\n\nYou\n%s\n\nAssistant\n%s", s.ID, turn, s.Turns,
			omtSessionExcerpt(s.Messages[i], 4096), omtSessionExcerpt(s.Messages[i+1], 4096)),
		Actions: []Action{omtSessionTurnPageAction(s.ID, "Back to checkpoint", (s.Turns-turn)/omtSessionTurnPage*omtSessionTurnPage)},
	}
	if !contextMode {
		page.Actions = append(page.Actions, Action{Label: "Preview fork after this turn", Op: "fork", Key: fmt.Sprintf("%s:%d", s.ID, turn)})
	}
	return page, nil
}

func omtSessionRestore(s engine.Session, turn int, fork bool) (Page, error) {
	if turn < 1 || turn > s.Turns {
		return Page{}, ErrInvalid
	}
	count := turn * 2
	checkpoint := omtSessionCheckpoint(s)
	checkpoint.Messages, checkpoint.Fork = s.Messages[:count:count], fork
	bytes := omtSerializedChatSize(checkpoint.Messages)
	if bytes+4 > plan.MaxModelPromptBytes {
		return Page{}, errors.New("these turns leave no room for a new message; choose an earlier turn or use Context management")
	}
	action := "Resume checkpoint"
	if fork {
		action = "Fork checkpoint"
	}
	return Page{
		Text: fmt.Sprintf("%s #%s\n\nDestination: %s / %s · binding %s…\nKeeps turns 1–%d of %d (%d history JSON bytes; %d omitted).\n\nApply to replace the current transcript only if your draft is empty. The exact recorded messages will appear in chat. The source stays unchanged; nothing is sent.",
			action, s.ID, s.Account, s.Model, s.Binding[:8], turn, s.Turns, bytes, s.Turns-turn),
		Actions:    []Action{{Label: "Back to checkpoint", Op: "inspect", Key: s.ID}},
		Checkpoint: checkpoint,
	}, nil
}

func omtSessionCheckpoint(s engine.Session) *Checkpoint {
	return &Checkpoint{ID: s.ID, Account: s.Account, Model: s.Model, Binding: s.Binding}
}

func omtSerializedChatSize(messages []string) int {
	data, _ := json.Marshal(messages)
	return len(data)
}

func omtSessionExcerpt(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit] + "… [truncated]"
}
