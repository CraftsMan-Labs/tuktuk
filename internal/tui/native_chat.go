package tui

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
	"tuktuk/internal/pathsearch"
	"tuktuk/internal/plan"
)

const chatMaxTurns = 4

type chatPreview struct {
	request            engine.ChatRequest
	messages           []string
	binding, workspace string
	scroll             int
}

func (d destination) nativeTools() (tools []string, grant string) {
	tools = []string{"calculate", "text_stats"}
	if d.localFind {
		tools = append(tools, "find_path")
	}
	if d.mode == "local" && d.grant != nil {
		for _, tool := range d.grant.Tools {
			if contract, ok := agent.ContractFor(tool); ok && contract.Execution == agent.WorkspaceRead {
				tools = append(tools, tool)
				grant = d.grant.ID
			}
		}
	}
	return tools, grant
}

func (a *console) reviewChat(p *chatPreview) {
	d := a.chat.target
	p.scroll = a.scroll
	a.overlay("chat-consent")
	a.chat.preview = p
	a.lines = []string{
		d.account + " / " + d.name + " - " + billingMode(d.mode),
		"Identity  " + quote(d.identity),
		"Destination  " + quote(model.Endpoint(d.mode, d.url)),
		fmt.Sprintf("Authorize up to %d model requests (including the reply).", p.request.MaxTurns),
		"Tools  " + strings.Join(p.request.Tools, ", "),
		"Tool inputs and results may be sent back to this model.",
	}
	if slices.Contains(p.request.Tools, "find_path") {
		a.lines = append(a.lines, "Machine and home searches require separate review.", findPrivacyNotice(d.localFind && sharesFiles(d.fileSharing)))
	}
	if p.workspace != "" {
		a.lines = append(a.lines, "Staged read-only grant  "+p.workspace)
		for _, path := range d.grant.Files {
			a.lines = append(a.lines, "  "+quote(path))
		}
	}
	a.lines = append(a.lines, "", "Exact prompt before policy redaction", p.request.Prompt)
	a.rebuild()
}

func (a *console) submitChat(p *chatPreview) {
	c := &a.chat
	// A destination-bound draft must not be recalled in a different chat.
	if c.draftSource.binding == "" {
		c.rememberDraft()
	}
	c.draftSource = modelKey{}
	c.runID, c.callCount = "", 0
	c.messages = p.messages
	c.draft, c.cursor = "", 0
	a.transcript()
	a.load(query{kind: "submit", chat: p, command: &action{"chat", "chat", p.request.CommandID, []byte(encoded(p.request))}})
}

func (a *console) authorizeChat(p *chatPreview, v *engine.View) {
	if v != nil {
		a.chat.runID = v.ID
	}
	cmd, ok := p.authorization(v)
	if !ok {
		a.failChat("Preview mismatch. Not sent to the model. Check /runs.")
		return
	}
	cmd.CommandID = home.Token(16)
	a.transcript()
	a.load(query{kind: "submit", id: v.ID, command: &action{"authorize", "runs/" + v.ID + "/model", cmd.CommandID, []byte(encoded(cmd))}})
}

func (p *chatPreview) authorization(v *engine.View) (engine.ModelRequest, bool) {
	if !validChatView(v) || v.Status != "pending" || v.Tasks[0].Phase != "model" || v.Tasks[0].Output != nil || len(v.Tasks[0].ToolCalls) != 0 {
		return engine.ModelRequest{}, false
	}
	m := v.Tasks[0].Model
	r := p.request
	if m == nil || m.Seq < 1 || m.Seq > v.LastSeq || m.Binding != "" || m.Warning != "" ||
		m.Account != r.Account || m.Model != r.Model || m.Prompt != r.Prompt {
		return engine.ModelRequest{}, false
	}
	if r.MaxTurns != 0 {
		g := m.Agent
		if g == nil || g.Turn != 1 || g.MaxTurns != r.MaxTurns || !slices.Equal(g.Tools, r.Tools) || len(g.History) != 0 ||
			g.Workspace != "" || g.Proposal != nil || g.Find != nil || g.Draft != "" || g.ReviewFinal {
			return engine.ModelRequest{}, false
		}
	} else if m.Agent != nil {
		return engine.ModelRequest{}, false
	}
	return engine.ModelRequest{TaskID: v.ID, Seq: m.Seq, Binding: p.binding, MaxTurns: r.MaxTurns, Workspace: p.workspace}, true
}

func validChatView(v *engine.View) bool {
	return v != nil && plan.ValidID(v.ID) && v.PlanID == "chat" && len(v.Tasks) == 1 && v.Tasks[0].ID == v.ID && v.LastSeq >= 1
}

func (c *conversation) addToolCall(call *agent.Observation, after int) {
	c.callCount++
	if call.Tool == "find_path" {
		for i := len(c.entries) - 1; i >= 0 && c.entries[i].after == after; i-- {
			f := c.entries[i].find
			if f != nil && f.bound != nil && f.bound.runID == c.runID && f.bound.callID == call.CallID {
				// The review row already shows this call, with its private scope
				// and, if available, the transient results from the decision.
				return
			}
		}
		c.entries = append(c.entries, transcriptEntry{after: after, findStatus: findStatus(call.Result)})
		return
	}
	c.entries = append(c.entries, transcriptEntry{after: after, call: call})
}

func (c *conversation) addToolCalls(calls []agent.Observation, after int) {
	// A streamed tool is already committed. The receipt includes it again.
	for i := c.callCount; i < len(calls); i++ {
		c.addToolCall(&calls[i], after)
	}
}

func (t *transcriptLayout) toolCall(entry transcriptEntry) int {
	t.fittingWidth = 1
	if entry.findStatus != "" {
		t.wrap("Local search · "+entry.findStatus, "", "  ", transcriptLocal, true, nil)
		t.add("", transcriptBody)
		return t.finishWidth()
	}
	call := entry.call
	t.wrap("Tool · "+chatSafe(call.Tool), "", "  ", transcriptLocal, false, nil)
	for i, text := range [2]string{call.Input, call.Result} {
		prefix := "  Input: "
		if i == 1 {
			prefix = "  Result: "
		}
		for line := range strings.SplitSeq(text, "\n") {
			t.wrap(chatSafe(line), prefix, "    ", transcriptCode, false, nil)
			prefix = "    "
		}
	}
	t.add("", transcriptBody)
	return t.finishWidth()
}

func findStatus(result string) string {
	switch result {
	case agent.FindPrivate:
		return "Complete (private results not saved)"
	case agent.FindDeclined:
		return "Declined"
	case agent.FindIncomplete:
		return "Incomplete"
	default:
		if pathsearch.ValidShared(result) {
			return sharedFindStatus
		}
		return "Status unavailable"
	}
}

func (a *console) finishChat(v *engine.View, decidedSeq int) {
	c := &a.chat
	c.partial = ""
	if !validChatView(v) || c.runID != v.ID {
		a.failChat("Invalid chat receipt. Inspect /runs; do not resend.")
		return
	}
	t := &v.Tasks[0]
	c.addToolCalls(t.ToolCalls, len(c.messages))
	switch {
	case v.Status == "completed" && t.Output != nil:
		c.messages = append(c.messages, *t.Output)
		a.notice = ""
		a.transcript()
	case t.Phase == "find":
		f := pendingFind(v)
		m := t.Model
		if f == nil || f.bound.seq <= decidedSeq || m.Binding != c.target.binding || m.Account != c.target.account || m.Model != c.target.name ||
			m.Prompt != encoded(c.messages) {
			a.failChat("Find review mismatch. Inspect /runs; do not resend.")
			return
		}
		f.mode = c.target.fileSharing
		a.openFindTurn(f)
	case t.Model != nil && t.Model.Warning != "":
		a.failChat(t.Model.Warning)
	default:
		a.failChat("No reply. Inspect /runs; do not resend without checking the receipt.")
	}
}

func (a *console) failChat(notice string) {
	c := &a.chat
	if len(c.messages)%2 == 1 {
		// An unanswered question is never included in a later prompt. Keep
		// committed observations visible without making them model messages.
		c.messages = c.messages[:len(c.messages)-1]
		for i := len(c.entries) - 1; i >= 0 && c.entries[i].after > len(c.messages); i-- {
			c.entries[i].after = len(c.messages)
		}
	}
	c.partial = ""
	a.notice = notice
	a.transcript()
}

type findBinding struct {
	runID, taskID, callID string
	account, name, input  string
	seq, remaining        int
}

func pendingFind(v *engine.View) *findTurn {
	if !validChatView(v) || v.Status != "pending" {
		return nil
	}
	t := &v.Tasks[0]
	m := t.Model
	if t.Phase != "find" || m == nil || m.Seq < 1 || m.Seq > v.LastSeq || !model.ValidBinding(m.Binding) || m.Agent == nil {
		return nil
	}
	p := m.Agent
	f := p.Find
	if f == nil || f.Tool != "find_path" || f.Result != "" || f.Feedback != "" || !agent.ValidCallID(f.CallID) ||
		!slices.Contains(p.Tools, "find_path") || p.Turn < 1 || p.Turn >= p.MaxTurns || p.MaxTurns > agent.MaxTurns {
		return nil
	}
	target, ok := pathsearch.ParseQuery(f.Input)
	if !ok {
		return nil
	}
	remaining := p.MaxTurns - p.Turn
	if v.ModelAttemptsRemaining != nil {
		remaining = min(remaining, *v.ModelAttemptsRemaining)
	}
	return &findTurn{
		bound:  &findBinding{runID: v.ID, taskID: t.ID, callID: f.CallID, account: m.Account, name: m.Model, input: f.Input, seq: m.Seq, remaining: remaining},
		target: findRequest{Kind: target.Kind, Name: target.Name}, state: findReview,
	}
}

func (a *console) recoverFind() {
	f := pendingFind(&a.view)
	if f == nil {
		a.notice = "No valid pending find review. Refresh this run."
		return
	}
	t := &a.view.Tasks[0]
	m := t.Model
	messages := plan.ChatMessages(m.Prompt)
	if len(messages) == 0 || !plan.ValidID(m.Account) || !plan.ValidModelName(m.Model) {
		a.notice = "Invalid bound chat prompt"
		return
	}
	c := &a.chat
	d, ok := a.cachedDestination(m.Account, m.Model, m.Binding)
	if !ok {
		d = destination{account: m.Account, name: m.Model, binding: m.Binding}
	}
	if c.draft != "" && (d.modelKey() != c.target.modelKey() || (c.draftSource.binding != "" && c.draftSource != d.modelKey())) {
		a.notice = "Clear your other chat draft before opening this review"
		return
	}
	a.stopRequest()
	c.resetSession()
	c.setDestination(d)
	c.messages, c.runID = messages, a.view.ID
	c.addToolCalls(t.ToolCalls, len(messages))
	f.mode = d.fileSharing
	a.openChat()
	a.openFindTurn(f)
	if f.target.Kind != "folder" && !ok {
		a.load(query{kind: "find-models"})
	}
}

func (a *console) decideFind(f findTurn, scope, token string) {
	b := f.bound
	f.state = findSearching
	f.scan, f.preview = nil, nil
	switch scope {
	case "share":
	case "private":
		f.path = ""
	default:
		f.target.Scope = scope
		if scope == "reject" {
			f.state = findDeclining
		}
	}
	a.setFind(f)
	a.load(query{kind: "find-decision", id: b.runID, findDecision: engine.FindDecision{
		RunID: b.runID, TaskID: b.taskID, Seq: b.seq, CommandID: home.Token(16), Scope: scope, Token: token,
	}})
}

func (a *console) cancelBoundFind(f findTurn) {
	f.state = findCanceled
	f.scan, f.preview, f.output = nil, nil, ""
	if f.target.Scope == "reject" {
		f.target.Scope = ""
	}
	if a.pending.kind != "find-decision" || a.pending.findDecision.Scope != "share" {
		f.path = ""
	}
	a.setFind(f)
	b := f.bound
	cmd := engine.CancelRequest{TaskID: b.taskID, CommandID: home.Token(16)}
	a.load(query{kind: "find-cancel", id: b.runID, command: &action{
		verb: "cancel", path: "runs/" + b.runID + "/cancel", id: cmd.CommandID, body: []byte(encoded(cmd)),
	}})
}

func (b *findBinding) recordedResult(calls []agent.Observation) string {
	for _, call := range calls {
		if call.Tool == "find_path" && call.CallID == b.callID && call.Input == b.input {
			return call.Result
		}
	}
	return ""
}

func (a *console) boundFindResult(q query, u update) {
	follow := a.scroll >= a.maxScroll()
	f := *a.chat.latestFind()
	if u.err == nil && (!validChatView(u.view) || u.view.ID != f.bound.runID) {
		u.err = errors.New("Invalid find receipt")
	}
	if u.err != nil {
		f.path = ""
		f.state, f.output = findFailed, u.err.Error()
		a.setFind(f)
		a.failChat("Find receipt not confirmed. Ctrl-O inspects the run; do not resend.")
		return
	}
	result := f.bound.recordedResult(u.view.Tasks[0].ToolCalls)
	f.outcome = findStatus(result)
	if f.outcome != sharedFindStatus {
		f.path = ""
	}
	if u.findText != "" {
		f.output = u.findText
	}
	if q.kind == "find-decision" || result != "" {
		f.state = findComplete
		switch {
		case result == agent.FindDeclined:
			f.state, f.output = findCanceled, ""
		case result == agent.FindPrivate && f.output == "" && q.findDecision.Scope != "private":
			f.state = findUnavailable
		}
	} else if u.view.Status == "completed" {
		f.state = findUnavailable
	}
	a.setFind(f)
	heading := a.chatLayout.findHeading
	if q.kind == "find-cancel" && u.view.Status == "cancelled" {
		a.chat.addToolCalls(u.view.Tasks[0].ToolCalls, len(a.chat.messages))
		a.failChat("Run canceled")
		return
	}
	a.finishChat(u.view, f.bound.seq)
	if follow && !a.findActive() && (f.output != "" || f.path != "") {
		a.scroll = min(a.maxScroll(), heading)
	}
}

func (s api) sendFindDecision(ctx context.Context, req engine.FindDecision) (u update) {
	res, err := s.openPath(ctx, "ui/find?summary=1", []byte(encoded(req)), false, "")
	if err != nil {
		u.err = err
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		u.err = fmt.Errorf("Find decision failed (HTTP %d)", res.StatusCode)
		return
	}
	var reply struct {
		Text string       `json:"text"`
		View *engine.View `json:"view"`
	}
	reader := io.LimitedReader{R: res.Body, N: 16 << 20}
	if json.UnmarshalRead(&reader, &reply) != nil || reader.N == 0 || !validChatView(reply.View) || reply.View.ID != req.RunID || reply.View.LastSeq <= req.Seq {
		u.err = errors.New("Invalid find decision reply")
		return
	}
	u.view, u.findText = reply.View, reply.Text
	return
}
