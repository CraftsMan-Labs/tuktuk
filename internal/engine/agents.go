package engine

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"

	"tuktuk/internal/agent"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
	"tuktuk/internal/workspace"
)

const (
	agentBudget       modelFailure = "agent_budget_exhausted"
	agentInterrupted  modelFailure = "agent_interrupted"
	agentInvalidReply modelFailure = "agent_invalid_reply"
	agentToolDenied   modelFailure = "agent_tool_denied"
	agentPromptLimit  modelFailure = "agent_prompt_limit"
	runBudget         modelFailure = "run_budget_exhausted"
)

type agentState struct {
	attempts  int
	prompt    string
	history   []agent.Observation
	workspace string
	pending   *workspaceAction
	find      *agent.Observation
	findScan  *findScan
	draft     string
}

func (a *agentState) promptTooLarge() bool { return len(a.prompt) > agent.MaxPromptBytes }

func (m *modelState) preview(s plan.Step, phase string) *ModelPreview {
	if m.agent == nil && phase != "model" {
		return nil
	}
	p := &ModelPreview{
		Account: s.Account, Model: s.Model, Prompt: s.Prompt, Seq: m.seq,
		Binding: m.lockedBinding, Warning: m.warning,
	}
	if a := m.agent; a != nil {
		turn := a.attempts
		if (phase == "model" || phase == "agent") && turn < s.MaxTurns {
			turn++
		}
		p.Prompt = a.prompt
		p.Agent = &agent.Preview{
			Turn: turn, MaxTurns: s.MaxTurns, Tools: slices.Clone(s.Tools), History: slices.Clone(a.history),
			Workspace: a.workspace, ReviewFinal: s.ReviewFinal, Draft: a.draft,
		}
		if phase == "find" && a.find != nil {
			proposal := *a.find
			p.Agent.Find = &proposal
		}
		if a.pending != nil {
			proposal := a.pending.proposal
			if proposal.Check != nil {
				check := *proposal.Check
				check.Args = slices.Clone(check.Args)
				proposal.Check = &check
			}
			p.Agent.Proposal = &proposal
		}
	}
	return p
}

func (t *task) agentIntent(c ModelRequest, actor string) change {
	m := t.model
	intent := t.change("agent.intent", Checkpoint{"waiting", t.StepID, "infer"})
	intent.Model = &modelAttempt{Seq: c.Seq, Binding: c.Binding, MaxTurns: c.MaxTurns, Workspace: c.Workspace}
	intent.Turn, intent.Prompt = m.agent.attempts+1, m.agent.prompt
	intent.Actor, intent.CommandID = actor, c.CommandID
	return intent
}

func (t *task) autoAgentIntent(s plan.Step) change {
	return t.agentIntent(ModelRequest{Seq: t.model.seq, Binding: t.model.lockedBinding, MaxTurns: s.MaxTurns, Workspace: t.model.agent.workspace}, "")
}

func (t *task) agentResult(kind string, to Checkpoint) change {
	c := t.change(kind, to)
	c.Turn = t.model.agent.attempts
	if t.Phase == "infer" || t.Phase == "apply" || t.Phase == "find_apply" {
		c.IntentSeq = t.model.intentSeq
	}
	return c
}

func (t *task) agentFailure(s plan.Step, kind string, reason modelFailure, blocked bool) change {
	exhausted := t.model.agent.attempts == s.MaxTurns
	c := t.agentResult(kind, Checkpoint{"waiting", s.ID, "model"})
	if kind == "agent.failed" || kind == "agent.uncertain" && exhausted && !blocked {
		terminal := t.finish(kind, "failed")
		c.To, c.Outcome = terminal.To, terminal.Outcome
	}
	c.ModelReason = reason
	budget := func() string {
		return fmt.Sprintf("The agent used all %d model attempts without a final answer.", s.MaxTurns)
	}
	switch reason {
	case agentBudget:
		c.Error = budget()
	case agentInterrupted:
		c.Turn++
		c.Error = "The agent was interrupted between model requests. Confirm again to continue."
	case agentInvalidReply:
		c.Error = "The model did not return a valid final answer or tool request."
	case agentToolDenied:
		c.Error = "The model requested a tool not allowed for this agent."
	case workspaceDenied:
		c.Error = "Workspace access failed. Check the grant, file, input and size limits."
	case workspaceStale:
		c.Error = "The reviewed file or check changed. No workspace action was applied."
	case workspaceUnconfirmed:
		c.Error = "Workspace action not confirmed. Inspect the file or checker before starting another run. No automatic retry."
	case agentPromptLimit:
		c.Turn++
		c.Error = "The assembled agent prompt exceeded the model input limit."
	case modelStopped:
		c.Error = "The agent stopped before applying a model reply."
	default:
		c.Error = reason.warning()
	}
	if kind == "agent.uncertain" {
		c.Error += " " + modelUncertainWarning
		if exhausted && !blocked {
			c.Error += " " + budget()
		}
	}
	return c
}

func (t *task) nextAgentFailure() modelFailure {
	switch {
	case t.model.agent.promptTooLarge():
		return agentPromptLimit
	case !policy.RecordedOperator(t.model.actor, policy.ModelInfer):
		return modelUnauthorized
	default:
		return ""
	}
}

func (r *run) nextAgent(t *task, s plan.Step) change {
	if failure := t.nextAgentFailure(); failure != "" {
		return t.agentFailure(s, "agent.failed", failure, false)
	}
	if t.model.recovered {
		return t.agentFailure(s, "agent.paused", agentInterrupted, false)
	}
	return t.autoAgentIntent(s)
}

func (t *task) agentAnswer(s plan.Step, answer *string) change {
	var c change
	if s.ReviewFinal {
		c = t.agentResult("agent.drafted", Checkpoint{"waiting", s.ID, "answer"})
	} else {
		c = t.agentResult("agent.completed", executable(s.NextStep))
	}
	c.Output = answer
	return c
}

func (r *run) expectedAgent(t *task, s plan.Step, c change) (change, bool) {
	if s.Type != "agent" || t.model == nil || t.model.agent == nil {
		return change{}, false
	}
	if s.Chat {
		switch t.Phase {
		case "find":
			var result string
			if c.Observation != nil && c.Decision == "share" {
				result = c.Observation.Result
			}
			return r.findDecision(t, c.Actor, c.CommandID, c.findReceipt(), result)
		case "find_apply":
			return t.findFinished(c.Resolution)
		}
	}
	blocked := t.Blocked()
	switch t.Phase {
	case "workspace", "apply":
		return r.expectedWorkspace(t, s, c)
	case "model":
		if blocked {
			break
		}
		if t.model.agent.promptTooLarge() {
			return t.agentFailure(s, "agent.failed", agentPromptLimit, false), true
		}
		if c.Kind == "agent.intent" && c.Model != nil {
			request := c.modelRequest()
			if _, used := r.modelCommands[command{c.Actor, c.CommandID}]; request.valid() && !used {
				return r.modelIntent(t, s, c.Actor, request)
			}
		}
	case "agent":
		if blocked {
			break
		}
		if failure := t.nextAgentFailure(); failure != "" {
			return t.agentFailure(s, "agent.failed", failure, false), true
		}
		if c.Kind == "agent.intent" {
			return t.autoAgentIntent(s), true
		}
		return t.agentFailure(s, "agent.paused", agentInterrupted, false), true
	case "infer":
		finalTurn := t.model.agent.attempts == s.MaxTurns
		switch c.Kind {
		case "agent.find":
			if !blocked && !finalTurn && s.Chat {
				return t.expectedFind(s, c.Observation)
			}
		case "agent.proposed":
			if !blocked && !finalTurn && !s.Chat {
				return t.expectedProposal(s, c)
			}
		case "agent.observed":
			if !blocked && !finalTurn && c.Observation != nil {
				if s.Chat && !t.validNativeCall(s, *c.Observation) {
					break
				}
				if workspaceRead(c.Observation.Tool) {
					return t.expectedRead(s, c.Observation)
				}
				o, err := agent.Observe(c.Observation.Tool, c.Observation.Input, s.Tools)
				if err == nil {
					if s.Chat {
						o.CallID = c.Observation.CallID
					}
					expected := t.agentResult(c.Kind, Checkpoint{"waiting", s.ID, "agent"})
					expected.Observation = o
					return expected, true
				}
			}
		case "agent.completed", "agent.drafted":
			if !blocked && c.Output != nil && strings.TrimSpace(*c.Output) != "" && len(*c.Output) <= model.MaxOutputBytes {
				if s.Chat {
					return t.agentAnswer(s, c.Output), true
				}
				// A recorded final must fit inside a feasible provider reply.
				wire, err := json.Marshal(struct {
					Final string `json:"final"`
				}{*c.Output})
				if err == nil && len(wire) <= model.MaxOutputBytes {
					return t.agentAnswer(s, c.Output), true
				}
			}
		case "agent.paused":
			if blocked {
				return t.agentFailure(s, c.Kind, modelStopped, true), true
			}
		case "agent.uncertain":
			switch c.ModelReason {
			case modelUnconfirmed, modelOutputLimit, modelUnauthorized, modelUsageLimit, modelNotGranted, modelUnavailable:
				return t.agentFailure(s, c.Kind, c.ModelReason, blocked), true
			}
		case "agent.failed":
			if !blocked {
				switch c.ModelReason {
				case runBudget:
					if !finalTurn && r.modelBudgetExhausted() {
						return r.agentLimit(t, s), true
					}
				case agentBudget:
					if finalTurn {
						return t.agentFailure(s, c.Kind, c.ModelReason, false), true
					}
				case agentToolDenied:
					if !finalTurn {
						return t.agentFailure(s, c.Kind, c.ModelReason, false), true
					}
				case workspaceDenied:
					if !finalTurn && t.model.agent.workspace != "" {
						return t.agentFailure(s, c.Kind, c.ModelReason, false), true
					}
				case agentInvalidReply, modelBindingChanged, modelUnauthorized, modelUsageLimit,
					modelNotGranted, modelUnavailable, modelDisabled, modelInspection, modelTokenCap:
					return t.agentFailure(s, c.Kind, c.ModelReason, false), true
				}
			}
		}
	}
	return change{}, false
}

func (r *run) installAgent(t *task, seq int, c change) {
	if c.Kind == "agent.requested" {
		if r.plan.Steps[t.StepID].Chat {
			t.toolCalls = nil
		}
		t.model = &modelState{seq: seq, agent: &agentState{prompt: c.Prompt, history: []agent.Observation{}}}
		return
	}
	m := t.model
	a := m.agent
	switch c.Kind {
	case "agent.intent":
		if c.CommandID != "" {
			r.recordModelCommand(c)
			a.workspace = c.Model.Workspace
			m.actor, m.lockedBinding = c.Actor, c.Model.Binding
		}
		m.intentSeq, m.attemptBinding = seq, c.Model.Binding
		m.recovered, m.warning = false, ""
		a.attempts = c.Turn
	case "agent.drafted":
		m.seq, m.intentSeq, m.recovered = seq, 0, false
		a.draft = *c.Output
	case "agent.accepted", "agent.declined", "agent.revised":
		r.recordAgentReview(c)
		switch c.Kind {
		case "agent.accepted":
			answer := a.draft
			t.output = &answer
		case "agent.revised":
			a.pending, a.draft = nil, ""
			a.history = append(a.history, *c.Observation)
			a.prompt, m.seq = c.nextPrompt, seq
		}
	case "agent.proposed":
		m.seq, m.intentSeq, m.recovered = seq, 0, false
		a.pending = &workspaceAction{*c.Observation, *c.Proposal}
	case "agent.find":
		m.seq, m.intentSeq, m.recovered = seq, 0, false
		a.find = c.Observation
	case "agent.find_decided", "agent.find_finished":
		if c.Kind == "agent.find_decided" {
			r.recordFindCommand(c)
		}
		if c.Observation == nil {
			// The operator approved the pinned proposal; only its original command can scan.
			m.intentSeq, m.recovered = seq, false
		} else {
			a.find, a.findScan = nil, nil
			m.seq, m.intentSeq, m.recovered, m.warning = seq, 0, false, c.Error
			a.history = append(a.history, *c.Observation)
			t.toolCalls = a.history
		}
	case "agent.approved", "agent.rejected":
		r.recordWorkspaceCommand(c)
		m.intentSeq, m.recovered = seq, false
	case "agent.observed", "agent.uncertain", "agent.paused":
		a.pending = nil
		m.seq, m.intentSeq, m.recovered, m.warning = seq, 0, false, c.Error
		if c.Observation != nil {
			a.history = append(a.history, *c.Observation)
			if c.Observation.CallID != "" {
				t.toolCalls = a.history
			}
		}
		if c.Kind != "agent.paused" && (t.Phase == "model" || t.Phase == "agent") {
			if s := r.plan.Steps[t.StepID]; !s.Chat && a.attempts < s.MaxTurns {
				a.prompt = r.plan.AgentProtocol.TurnPrompt(s.Prompt, s.Tools, a.history, a.attempts+1, s.MaxTurns)
			}
		}
	case "agent.completed":
		t.output = c.Output
	}
	switch t.Phase {
	case "infer", "agent", "model", "workspace", "apply", "answer", "find", "find_apply":
	default:
		t.model = nil
	}
}

func (e *Engine) commitAgentObservation(r *run, t *task, c change) {
	onTool := t.model.onTool
	if e.commit(r, c) == nil && onTool != nil && c.Observation != nil && c.Observation.CallID != "" {
		r.mu.Unlock()
		defer r.mu.Lock()
		onTool(e.life.ctx, *c.Observation)
	}
}

func (r *run) agentLimit(t *task, s plan.Step) change {
	c := t.agentFailure(s, "agent.failed", runBudget, false)
	c.Error = r.modelBudgetError()
	return c
}

func (e *Engine) dispatchAgentLocked(r *run, t *task, s plan.Step) {
	m := t.model
	finish := func(kind string, reason modelFailure) {
		e.commit(r, t.agentFailure(s, kind, reason, t.Blocked()))
	}
	switch {
	case m.recovered:
		// An intent alone does not prove whether a POST reached the provider.
		finish("agent.uncertain", modelUnconfirmed)
		return
	case t.Blocked():
		finish("agent.paused", modelStopped)
		return
	case !e.modelDispatchPolicy(r, t, s).Allowed:
		finish("agent.failed", modelScopeFailure())
		return
	case s.Chat && hasPrivateFind(s.Tools) && !findProfileAllowed():
		finish("agent.failed", modelDisabled)
		return
	}
	out, err := e.inferModelLocked(r, t, s, m.agent.prompt)
	switch {
	case err == ErrStopping:
		return
	case errors.Is(err, model.ErrUncertain):
		finish("agent.uncertain", modelFailureReason(err))
		return
	case t.Blocked():
		finish("agent.paused", modelStopped)
		return
	case errors.Is(err, agent.ErrToolNotAllowed) && s.Chat:
		reason := agentToolDenied
		if m.agent.attempts == s.MaxTurns {
			reason = agentBudget
		}
		finish("agent.failed", reason)
		return
	case err != nil:
		finish("agent.failed", modelFailureReason(err))
		return
	}
	finalTurn := m.agent.attempts == s.MaxTurns
	tools := s.Tools
	if finalTurn {
		tools = nil // The last prompt asks for a final answer only.
	}
	var answer string
	var observation *agent.Observation
	if s.Chat {
		answer, observation, err = t.nativeReply(s, out, tools)
	} else {
		answer, observation, err = agent.Parse(out.Text, tools)
	}
	switch {
	case finalTurn && errors.Is(err, agent.ErrToolNotAllowed):
		finish("agent.failed", agentBudget)
	case errors.Is(err, agent.ErrToolNotAllowed):
		finish("agent.failed", agentToolDenied)
	case err != nil:
		finish("agent.failed", agentInvalidReply)
	case observation != nil && r.modelBudgetExhausted():
		e.commit(r, r.agentLimit(t, s))
	case observation != nil && observation.Tool == privateFindTool:
		e.commit(r, t.agentFind(observation))
	case observation != nil && workspace.IsTool(observation.Tool):
		e.prepareWorkspaceLocked(r, t, s, *observation)
	case observation != nil:
		c := t.agentResult("agent.observed", Checkpoint{"waiting", s.ID, "agent"})
		c.Observation = observation
		e.commitAgentObservation(r, t, c)
	default:
		e.commit(r, t.agentAnswer(s, &answer))
	}
}
