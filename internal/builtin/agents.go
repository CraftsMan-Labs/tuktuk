package builtin

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

var agentsPlugin = Plugin{
	ID:          "agents",
	Title:       "Agent Monitor",
	Permission:  "agents:read",
	Description: "Read workflow agent progress, review status and bounded answer previews.",
	Open:        openAgents,
}

var errInvalidAgentAction = errors.New("invalid agent monitor action")

func openAgents(ctx context.Context, host Host, req Request) (Page, error) {
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	if host.Engine == nil {
		return Page{}, errors.New("agent monitor requires a running TukTuk engine")
	}
	if req.Input != "" {
		return Page{}, errInvalidAgentAction
	}
	if req.Op == "open" && req.Key == "" {
		return listAgents(host.Engine.AgentMonitor(engine.AgentID{})), nil
	}
	if req.Op != "active" && req.Op != "inspect" {
		return Page{}, errInvalidAgentAction
	}
	id, ok := parseAgentKey(req.Key)
	if !ok {
		return Page{}, errInvalidAgentAction
	}
	if req.Op == "active" {
		return listAgents(host.Engine.AgentMonitor(id)), nil
	}
	if agent, ok := host.Engine.InspectAgent(id); ok {
		return showAgent(agent), nil
	}
	return Page{
		Text:    "This agent is no longer active and its result is not in the monitor's recent results.",
		Actions: []Action{{Label: "Agent list", Op: "open"}},
	}, nil
}

func parseAgentKey(key string) (engine.AgentID, bool) {
	runID, stepID, ok := strings.Cut(key, "/")
	if !ok || len(runID) != 32 || !plan.ValidID(stepID) {
		return engine.AgentID{}, false
	}
	for i := range len(runID) {
		b := runID[i]
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return engine.AgentID{}, false
		}
	}
	return engine.AgentID{RunID: runID, StepID: stepID}, true
}

func agentKey(id engine.AgentID) string { return id.RunID + "/" + id.StepID }

func listAgents(page engine.AgentMonitorPage) Page {
	var text strings.Builder
	fmt.Fprintf(&text, "Active agents: %d\n", page.ActiveCount)
	actions := make([]Action, 0, len(page.Active)+len(page.Results)+1)
	add := func(a engine.AgentSummary) {
		name := a.PlanID + " / " + a.StepID + " · " + a.RunID[:8]
		fmt.Fprintf(&text, "\n%s\n  %s · %d/%d model attempts started\n", name, agentPhase(a.Phase), a.Attempts, a.MaxTurns)
		actions = append(actions, Action{Label: "Inspect " + name, Op: "inspect", Key: agentKey(a.AgentID)})
	}
	for _, a := range page.Active {
		add(a)
	}
	if page.Next != (engine.AgentID{}) {
		actions = append(actions, Action{Label: "More active agents", Op: "active", Key: agentKey(page.Next)})
	}
	if len(page.Results) != 0 {
		text.WriteString("\nResults from recent runs\n")
		for _, a := range page.Results {
			add(a)
		}
	}
	if page.ActiveCount == 0 && len(page.Results) == 0 {
		text.WriteString("\nNo workflow agents have been requested yet. Run a workflow with an agent step, then return here to monitor its progress. Use the workflow view to authorize model turns and handle reviews.")
	}
	return Page{Text: text.String(), Actions: actions}
}

func showAgent(a engine.AgentDetails) Page {
	var text strings.Builder
	fmt.Fprintf(&text, "%s / %s\nRun: %s\nTask: %s\nStatus: %s\nModel attempts started: %d of %d\nObservations: %d\n",
		a.PlanID, a.StepID, a.RunID, a.TaskID, agentPhase(a.Phase), a.Attempts, a.MaxTurns, a.Observations)
	if omtWorkerPlanID(a.PlanID, vibePrefix) {
		text.WriteString("Delegated worker. Open Vibe workers for its director, sibling tasks, and controls.\n")
	}
	if a.LastTool != "" {
		fmt.Fprintf(&text, "Latest observation: %s\n", a.LastTool)
	}
	if a.Warning != "" {
		fmt.Fprintf(&text, "\n%s\n", agentPlainText(a.Warning))
	}
	if a.Answer != "" {
		heading := "Result"
		if a.Phase != "completed" {
			heading = "Draft (not accepted)"
		}
		fmt.Fprintf(&text, "\n%s\n%s", heading, agentPlainText(a.Answer))
		if a.Truncated {
			text.WriteString("\n[Preview truncated]")
		}
	}
	return Page{Text: text.String(), Actions: []Action{{Label: "Agent list", Op: "open"}}}
}

func agentPlainText(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' || r >= '\u202a' && r <= '\u202e' || r >= '\u2066' && r <= '\u2069' {
			return unicode.ReplacementChar
		}
		return r
	}, text)
}

func agentPhase(phase string) string {
	switch phase {
	case "model":
		return "Awaiting model authorization"
	case "queued":
		return "Model turn queued"
	case "infer":
		return "Model turn in progress"
	case "agent":
		return "Preparing next turn"
	case "workspace":
		return "Awaiting workspace review"
	case "apply":
		return "Workspace action authorized"
	case "answer":
		return "Awaiting final answer review"
	case "stopping":
		return "Stopping"
	case "halted":
		return "Halted by a storage error"
	case "completed":
		return "Completed"
	case "cancelled":
		return "Cancelled"
	case "expired":
		return "Expired"
	case "failed":
		return "Failed"
	case "rejected":
		return "Rejected"
	default:
		return phase
	}
}

// Agent Monitor remains read-only; only the Vibe grant reaches these commands.
func vibeAgentAction(ctx context.Context, host Host, v engine.View, parts []string, req Request) (Page, error) {
	if len(parts) < 2 || !plan.ValidID(parts[1]) {
		return Page{}, ErrInvalid
	}
	task, ok := omtTask(v, parts[1])
	if !ok || (task.ParentID != v.ID && task.ID != v.ID) {
		return Page{}, engine.ErrMissing
	}
	key := v.ID + "/" + task.ID
	e := host.Engine.WithoutCommandHistory()
	if req.Op == "cancel" {
		if len(parts) != 2 {
			return Page{}, ErrInvalid
		}
		if task.State != "cancelled" {
			view, err := e.Cancel(policy.Operator, v.ID, engine.CancelRequest{TaskID: task.ID, CommandID: vibeCommand("stop", key)})
			if err != nil {
				return Page{}, err
			}
			v = view
		}
		return showVibeRun(v)
	}
	if task.ID == v.ID || !strings.HasPrefix(task.ID, "c-worker-") {
		return Page{}, ErrInvalid
	}
	if req.Op == "worker" && len(parts) == 2 {
		return vibeWorkerPage(host.Engine, v, task, key), nil
	}
	if len(parts) < 3 {
		return Page{}, ErrInvalid
	}
	seq, err := strconv.Atoi(parts[2])
	if err != nil || seq < 1 || seq > v.LastSeq || strconv.Itoa(seq) != parts[2] {
		return Page{}, ErrInvalid
	}
	key += "/" + parts[2]
	switch req.Op {
	case "destination":
		if len(parts) != 3 || task.Phase != "model" || task.Model == nil || !vibeModelScope(task.Model) || task.Model.Seq != seq {
			return Page{}, engine.ErrConflict
		}
		return vibeDestination(ctx, host, task, key)
	case "authorize":
		if len(parts) != 4 || !model.ValidBinding(parts[3]) || task.Model != nil && !vibeModelScope(task.Model) {
			return Page{}, ErrInvalid
		}
		return authorizeVibe(ctx, host.Engine, v, engine.ModelRequest{
			TaskID: task.ID, Seq: seq, Binding: parts[3], CommandID: vibeCommand("model", key), MaxTurns: 2,
		})
	case "accept", "reject", "revise":
		if len(parts) != 3 || (req.Op == "revise" && !agent.ValidFeedback(req.Input)) || task.Model != nil && !vibeModelScope(task.Model) {
			return Page{}, ErrInvalid
		}
		view, err := e.ReviewAgent(policy.Operator, v.ID, engine.AgentReview{
			TaskID: task.ID, Seq: seq, CommandID: vibeCommand("review", key), Decision: req.Op, Feedback: req.Input,
		})
		if err != nil {
			return Page{}, err
		}
		updated, _ := omtTask(view, task.ID)
		return vibeWorkerPage(host.Engine, view, updated, v.ID+"/"+task.ID), nil
	default:
		return Page{}, ErrInvalid
	}
}

func vibeModelScope(m *engine.ModelPreview) bool {
	return m.Agent != nil && m.Agent.MaxTurns == 2 && m.Agent.ReviewFinal && m.Agent.Workspace == "" && slices.Equal(m.Agent.Tools, vibeTools)
}

func vibeCommand(op, key string) string {
	return "vibe-" + omtDigest([]byte(op+"\x00"+key))[:48]
}

func vibeWorkerPage(e *engine.Engine, v engine.View, task engine.Task, key string) Page {
	var text strings.Builder
	agentID := engine.AgentID{RunID: v.ID, StepID: strings.TrimPrefix(task.ID, "c-")}
	progress, monitored := e.InspectAgent(agentID)
	phase := task.Phase
	if monitored {
		phase = progress.Phase
	}
	fmt.Fprintf(&text, "Worker: %s\nRun: %s\nDirector task: %s\nStatus: %s / %s\n", strings.TrimPrefix(task.ID, "c-worker-"), v.ID, task.ParentID, task.State, agentPhase(phase))
	if monitored {
		fmt.Fprintf(&text, "Attempts: %d/%d · observations: %d\n", progress.Attempts, progress.MaxTurns, progress.Observations)
		if progress.LastTool != "" {
			fmt.Fprintf(&text, "Latest observation: %s\n", progress.LastTool)
		}
		if progress.Warning != "" {
			fmt.Fprintf(&text, "%s\n", agentPlainText(progress.Warning))
		}
	}
	if task.Output != nil {
		fmt.Fprintf(&text, "\nAccepted result\n%s\n", vibePreview(*task.Output))
	}
	actions := []Action{{Label: "Refresh worker", Op: "worker", Key: key}, {Label: "Director and siblings", Op: "run", Key: v.ID}, {Label: "Run history", Op: "journal", Key: v.ID + "/0"}}
	if task.Phase != "done" && task.Phase != "cleanup" {
		actions = append(actions, Action{Label: "Stop worker", Op: "cancel", Key: key, Confirm: "Stop this worker without stopping its siblings? This cannot be undone."})
	}
	if m := task.Model; m != nil && vibeModelScope(m) {
		reviewKey := key + "/" + strconv.Itoa(m.Seq)
		switch task.Phase {
		case "model":
			fmt.Fprintf(&text, "\nParked at the authorization gate. Destination: %s / %s.\n", m.Account, m.Model)
			actions = append(actions, Action{Label: "Review model destination", Op: "destination", Key: reviewKey,
				Confirm: "Look up current bindings using the model catalog? This may contact configured providers but will not send worker prompts."})
		case "answer":
			fmt.Fprintf(&text, "\nDraft (not accepted)\n%s\n", vibePreview(m.Agent.Draft))
			actions = append(actions,
				Action{Label: "Accept answer", Op: "accept", Key: reviewKey, Confirm: "Accept this exact worker draft?"},
				Action{Label: "Reject answer", Op: "reject", Key: reviewKey, Confirm: "Reject this worker draft and finish the task?"})
			if m.Agent.Turn < m.Agent.MaxTurns && (v.ModelAttemptsRemaining == nil || *v.ModelAttemptsRemaining > 0) &&
				(v.OutputTokensRemaining == nil || *v.OutputTokensRemaining > 0) {
				actions = append(actions, Action{Label: "Steer worker", Op: "revise", Key: reviewKey, Prompt: "Revision feedback (up to 2048 bytes)",
					Confirm: "Request revision? The next model turn still requires authorization."})
			}
		}
	}
	return Page{Text: text.String(), Actions: actions}
}

func vibePreview(text string) string {
	const limit = 4096
	if len(text) <= limit {
		return agentPlainText(text)
	}
	end := limit
	for text[end]&0xc0 == 0x80 {
		end--
	}
	return agentPlainText(text[:end]) + "\n[Preview truncated]"
}

func vibeDestination(ctx context.Context, host Host, task engine.Task, key string) (Page, error) {
	m := task.Model
	accounts, err := model.List(ctx, host.Root)
	if err != nil {
		return Page{}, err
	}
	back := Action{Label: "Back to worker", Op: "worker", Key: key[:strings.LastIndexByte(key, '/')]}
	for _, account := range accounts {
		if account.Account != m.Account || account.Status != "ready" || !slices.Contains(account.Models, m.Model) ||
			!model.ValidBinding(account.Binding) || m.Binding != "" && account.Binding != m.Binding {
			continue
		}
		text := fmt.Sprintf("Authorize worker model turn\nAccount: %s (%s)\nModel: %s\nEndpoint: %s\nIdentity: %s\n\nThe exact current prompt is sent to this destination. The worker can use calculate and text_stats within the run budget. Continuing a pure-tool turn can use the remaining second attempt.\n\n%s",
			account.Account, account.Mode, m.Model, agentPlainText(account.URL), agentPlainText(account.Identity), agentPlainText(m.Prompt))
		return Page{Text: text, Actions: []Action{{Label: "Authorize this worker", Op: "authorize", Key: key + "/" + account.Binding,
			Confirm: "Send this worker prompt to the reviewed account and model under the remaining run budget?"}, back}}, nil
	}
	return Page{Text: "The pinned model destination is unavailable or its binding has changed. No prompt was sent. Review the model account or start a new, explicitly reviewed delegation.", Actions: []Action{back}}, nil
}

// Model drains may outlast the plugin request. Return only after the engine
// has committed the intent (or returned a final result); disconnects never
// grant a retry. Reserve at most four plugin-originated drains without a queue.
var vibeModelSlots = make(chan struct{}, 4)

func authorizeVibe(ctx context.Context, e *engine.Engine, v engine.View, req engine.ModelRequest) (Page, error) {
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	select {
	case vibeModelSlots <- struct{}{}:
	default:
		return Page{}, errors.New("worker authorization is busy; refresh progress before trying again")
	}
	type outcome struct {
		view engine.View
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		defer func() { <-vibeModelSlots }()
		view, err := e.WithoutCommandHistory().Model(policy.Operator, v.ID, req)
		done <- outcome{view, err}
	}()
	after := v.LastSeq
	for {
		view, changed, err := e.Page(v.ID, after, 16)
		if err != nil {
			return Page{}, err
		}
		for _, event := range view.Events {
			after = event.Seq
			var step omtTransition
			if event.Type == "task.transition" && json.Unmarshal(event.Payload, &step) == nil &&
				step.Kind == "agent.intent" && step.TaskID == req.TaskID && step.CommandID == req.CommandID &&
				step.Model != nil && step.Model.Binding == req.Binding {
				return showVibeRun(view)
			}
		}
		if after < view.LastSeq {
			continue
		}
		select {
		case result := <-done:
			if result.err != nil {
				return Page{}, result.err
			}
			return showVibeRun(result.view)
		case <-changed:
		case <-ctx.Done():
			return Page{}, ctx.Err()
		}
	}
}

type omtTransition struct {
	TaskID    string            `json:"taskId"`
	Kind      string            `json:"kind"`
	To        engine.Checkpoint `json:"to"`
	CommandID string            `json:"commandId"`
	Model     *struct {
		Binding string `json:"binding"`
	} `json:"model"`
}

func omtJournal(e *engine.Engine, v engine.View, cursor string) (Page, error) {
	after, err := strconv.Atoi(cursor)
	if err != nil || after < 0 || after > v.LastSeq || strconv.Itoa(after) != cursor {
		return Page{}, ErrInvalid
	}
	const size = 24
	history, _, err := e.Page(v.ID, after, size)
	if err != nil {
		return Page{}, err
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Run history · %s\nRun: %s · %d committed records\n\n", history.Status, v.ID, history.LastSeq)
	for _, event := range history.Events {
		var step omtTransition
		if event.Type == "task.transition" && json.Unmarshal(event.Payload, &step) == nil {
			fmt.Fprintf(&text, "%d · %s · %s → %s/%s\n", event.Seq, agentPlainText(step.TaskID), agentPlainText(step.Kind), agentPlainText(step.To.StepID), agentPlainText(step.To.Phase))
		} else {
			fmt.Fprintf(&text, "%d · %s\n", event.Seq, agentPlainText(event.Type))
		}
		after = event.Seq
	}
	actions := []Action{{Label: "Back to run", Op: "run", Key: v.ID}}
	if after < history.LastSeq {
		actions = append(actions, Action{Label: "Later events", Op: "journal", Key: v.ID + "/" + strconv.Itoa(after)})
	} else {
		actions = append(actions, Action{Label: "Check for new events", Op: "journal", Key: v.ID + "/" + strconv.Itoa(after)})
	}
	if cursor != "0" {
		actions = append(actions, Action{Label: "First events", Op: "journal", Key: v.ID + "/0"})
	}
	return Page{Text: text.String(), Actions: actions}, nil
}
