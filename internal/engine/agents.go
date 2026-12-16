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
)

const (
	agentBudget       modelFailure = "agent_budget_exhausted"
	agentInterrupted  modelFailure = "agent_interrupted"
	agentInvalidReply modelFailure = "agent_invalid_reply"
	agentToolDenied   modelFailure = "agent_tool_denied"
	agentPromptLimit  modelFailure = "agent_prompt_limit"
)

type agentState struct {
	attempts int
	prompt   string
	history  []agent.Observation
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
		if phase != "infer" && turn < s.MaxTurns {
			turn++
		}
		p.Prompt = a.prompt
		p.Agent = &agent.Preview{
			Turn: turn, MaxTurns: s.MaxTurns, Tools: slices.Clone(s.Tools), History: slices.Clone(a.history),
		}
	}
	return p
}

func (t *task) agentIntent(c ModelRequest, actor string) change {
	m := t.model
	intent := t.change("agent.intent", Checkpoint{"waiting", t.StepID, "infer"})
	intent.Model = &modelAttempt{Seq: c.Seq, Binding: c.Binding, MaxTurns: c.MaxTurns}
	intent.Turn, intent.Prompt = m.agent.attempts+1, m.agent.prompt
	intent.Actor, intent.CommandID = actor, c.CommandID
	return intent
}

func (t *task) autoAgentIntent(s plan.Step) change {
	return t.agentIntent(ModelRequest{Seq: t.model.seq, Binding: t.model.lockedBinding, MaxTurns: s.MaxTurns}, "")
}

func (t *task) agentResult(kind string, to Checkpoint) change {
	c := t.change(kind, to)
	c.Turn = t.model.agent.attempts
	if t.Phase == "infer" {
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

func (r *run) agentCanInfer(t *task, s plan.Step) bool {
	actor := t.model.actor
	return policy.Check(actor, "model:infer", r.ID).Allowed && policy.Check(actor, "model:infer", s.Account).Allowed
}

func (r *run) nextAgentFailure(t *task, s plan.Step) modelFailure {
	switch {
	case t.model.agent.promptTooLarge():
		return agentPromptLimit
	case !r.agentCanInfer(t, s):
		return modelUnauthorized
	default:
		return ""
	}
}

func (r *run) nextAgent(t *task, s plan.Step) change {
	if failure := r.nextAgentFailure(t, s); failure != "" {
		return t.agentFailure(s, "agent.failed", failure, false)
	}
	if t.model.recovered {
		return t.agentFailure(s, "agent.paused", agentInterrupted, false)
	}
	return t.autoAgentIntent(s)
}

func (r *run) expectedAgent(t *task, s plan.Step, c change) (change, bool) {
	if s.Type != "agent" || t.model == nil || t.model.agent == nil {
		return change{}, false
	}
	blocked := r.blocked(t)
	switch t.Phase {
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
		if failure := r.nextAgentFailure(t, s); failure != "" {
			return t.agentFailure(s, "agent.failed", failure, false), true
		}
		if c.Kind == "agent.intent" {
			return t.autoAgentIntent(s), true
		}
		return t.agentFailure(s, "agent.paused", agentInterrupted, false), true
	case "infer":
		finalTurn := t.model.agent.attempts == s.MaxTurns
		switch c.Kind {
		case "agent.observed":
			if !blocked && !finalTurn && c.Observation != nil {
				o, err := agent.Observe(c.Observation.Tool, c.Observation.Input, s.Tools)
				if err == nil {
					expected := t.agentResult(c.Kind, Checkpoint{"waiting", s.ID, "agent"})
					expected.Observation = o
					return expected, true
				}
			}
		case "agent.completed":
			if !blocked && c.Output != nil && strings.TrimSpace(*c.Output) != "" && len(*c.Output) <= model.MaxOutputBytes {
				// A recorded final must fit inside a feasible provider reply.
				wire, err := json.Marshal(struct {
					Final string `json:"final"`
				}{*c.Output})
				if err == nil && len(wire) <= model.MaxOutputBytes {
					expected := t.agentResult(c.Kind, executable(s.NextStep))
					expected.Output = c.Output
					return expected, true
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
				case agentBudget:
					if finalTurn {
						return t.agentFailure(s, c.Kind, c.ModelReason, false), true
					}
				case agentToolDenied:
					if !finalTurn {
						return t.agentFailure(s, c.Kind, c.ModelReason, false), true
					}
				case agentInvalidReply, modelBindingChanged, modelUnauthorized, modelUsageLimit,
					modelNotGranted, modelUnavailable, modelDisabled, modelInspection:
					return t.agentFailure(s, c.Kind, c.ModelReason, false), true
				}
			}
		}
	}
	return change{}, false
}

func (r *run) installAgent(t *task, seq int, c change) {
	if c.Kind == "agent.requested" {
		t.model = &modelState{seq: seq, agent: &agentState{prompt: c.Prompt, history: []agent.Observation{}}}
		return
	}
	m := t.model
	a := m.agent
	switch c.Kind {
	case "agent.intent":
		if c.CommandID != "" {
			r.recordModelCommand(c)
			m.actor, m.lockedBinding = c.Actor, c.Model.Binding
		}
		m.intentSeq, m.attemptBinding = seq, c.Model.Binding
		m.recovered, m.warning = false, ""
		a.attempts = c.Turn
	case "agent.observed", "agent.uncertain", "agent.paused":
		m.seq, m.intentSeq, m.recovered, m.warning = seq, 0, false, c.Error
		if c.Observation != nil {
			a.history = append(a.history, *c.Observation)
		}
		if c.Kind != "agent.paused" && (t.Phase == "model" || t.Phase == "agent") {
			if s := r.plan.Steps[t.StepID]; a.attempts < s.MaxTurns {
				a.prompt = agent.TurnPrompt(s.Prompt, s.Tools, a.history, a.attempts+1, s.MaxTurns)
			}
		}
	case "agent.completed":
		t.output = c.Output
	}
	if t.Phase != "infer" && t.Phase != "agent" && t.Phase != "model" {
		t.model = nil
	}
}

func (e *Engine) dispatchAgentLocked(r *run, t *task, s plan.Step) {
	m := t.model
	finish := func(kind string, reason modelFailure) {
		e.commit(r, t.agentFailure(s, kind, reason, r.blocked(t)))
	}
	switch {
	case m.recovered:
		// An intent alone does not prove whether a POST reached the provider.
		finish("agent.uncertain", modelUnconfirmed)
		return
	case r.blocked(t):
		finish("agent.paused", modelStopped)
		return
	case !r.agentCanInfer(t, s):
		finish("agent.failed", modelUnauthorized)
		return
	}
	text, err := e.inferModelLocked(r, t, s, m.agent.prompt)
	switch {
	case errors.Is(err, model.ErrUncertain):
		finish("agent.uncertain", modelFailureReason(err))
		return
	case r.blocked(t):
		finish("agent.paused", modelStopped)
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
	answer, observation, err := agent.Parse(text, tools)
	switch {
	case finalTurn && errors.Is(err, agent.ErrToolNotAllowed):
		finish("agent.failed", agentBudget)
	case errors.Is(err, agent.ErrToolNotAllowed):
		finish("agent.failed", agentToolDenied)
	case err != nil:
		finish("agent.failed", agentInvalidReply)
	case observation != nil:
		c := t.agentResult("agent.observed", Checkpoint{"waiting", s.ID, "agent"})
		c.Observation = observation
		e.commit(r, c)
	default:
		c := t.agentResult("agent.completed", executable(s.NextStep))
		c.Output = &answer
		e.commit(r, c)
	}
}
