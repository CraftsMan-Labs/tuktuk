package engine

import (
	"context"
	"errors"

	"tuktuk/internal/agent"
	"tuktuk/internal/deployment"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

const modelUncertainWarning = "An earlier model request may have executed. Retrying may result in duplicate billing."

// Only these engine-authored reasons, never a provider error string, may enter
// the journal. The event kind carries uncertainty independently of the reason.
type modelFailure string

const (
	modelBindingChanged modelFailure = "binding_changed"
	modelUnauthorized   modelFailure = "unauthorized"
	modelUsageLimit     modelFailure = "usage_limit"
	modelOutputLimit    modelFailure = "output_limit"
	modelNotGranted     modelFailure = "not_granted"
	modelUnavailable    modelFailure = "unavailable"
	modelDisabled       modelFailure = "profile_disabled"
	modelInspection     modelFailure = "inspection_blocked"
	modelTokenCap       modelFailure = "token_cap_unsupported"
	modelUnconfirmed    modelFailure = "unconfirmed"
	modelStopped        modelFailure = "stopped"
)

func (f modelFailure) warning() string {
	switch f {
	case modelBindingChanged:
		return "Model account details changed. Refresh model access and review the account again."
	case modelUnauthorized:
		return "Model authorization or consent is missing or expired. Restore account access before authorizing again."
	case modelUsageLimit:
		return "The model account reached its usage or rate limit."
	case modelOutputLimit:
		return "The response exceeded the model output limit."
	case modelNotGranted:
		return "The selected model is no longer available or granted for this account."
	case modelUnavailable:
		return "Model account is unavailable. Refresh model access before authorizing again."
	case modelDisabled:
		return "The deployment profile does not allow this model account."
	case modelInspection:
		return "Input inspection blocked this request. Review the prompt and account policy."
	case modelTokenCap:
		return "The provider cannot enforce this workflow's output token limit."
	case modelUnconfirmed:
		return "No completed model response was recorded."
	case modelStopped:
		return "The turn stopped before sending a model request."
	default:
		return ""
	}
}

func modelFailureReason(err error) modelFailure {
	switch {
	case errors.Is(err, model.ErrTokenCap), errors.Is(err, model.ErrTokenCapUnsupported):
		return modelTokenCap
	case errors.Is(err, model.ErrSensitiveInput), errors.Is(err, model.ErrInspectionRequired),
		errors.Is(err, model.ErrGovernanceBlocked), errors.Is(err, model.ErrGovernanceRequired):
		return modelInspection
	case errors.Is(err, model.ErrBinding):
		return modelBindingChanged
	case errors.Is(err, model.ErrAuth):
		return modelUnauthorized
	case errors.Is(err, model.ErrLimit):
		return modelUsageLimit
	case errors.Is(err, model.ErrOutputLimit):
		return modelOutputLimit
	case errors.Is(err, model.ErrNotAllowed):
		return modelNotGranted
	case errors.Is(err, model.ErrDisabled):
		return modelDisabled
	case errors.Is(err, model.ErrUnavailable):
		return modelUnavailable
	case errors.Is(err, model.ErrUncertain):
		return modelUnconfirmed
	default:
		return modelUnavailable
	}
}

type ModelPreview struct {
	Account string         `json:"account"`
	Model   string         `json:"model"`
	Prompt  string         `json:"prompt"`
	Seq     int            `json:"seq"`
	Binding string         `json:"binding,omitempty"`
	Warning string         `json:"warning,omitempty"`
	Agent   *agent.Preview `json:"agent,omitempty"`
}

type ModelRequest struct {
	TaskID    string `json:"taskId"`
	Seq       int    `json:"seq"`
	Binding   string `json:"binding"`
	CommandID string `json:"commandId"`
	MaxTurns  int    `json:"maxTurns,omitempty"`
	Workspace string `json:"workspace,omitempty"`
}

func (c ModelRequest) valid() bool {
	return plan.ValidID(c.TaskID) && c.Seq > 0 && model.ValidBinding(c.Binding) && plan.ValidID(c.CommandID)
}

type modelAttempt struct {
	Seq       int    `json:"seq"`
	Binding   string `json:"binding"`
	MaxTurns  int    `json:"maxTurns,omitempty"`
	Workspace string `json:"workspace,omitempty"`
}

type modelState struct {
	seq            int
	lockedBinding  string
	warning        string
	attemptBinding string
	intentSeq      int
	actor          string
	recovered      bool
	onDelta        func(context.Context, string) // Live delivery for one newly committed chat intent.
	onTool         func(context.Context, agent.Observation)
	agent          *agentState
}

func (e *Engine) Model(actor, id string, c ModelRequest) (View, error) {
	return e.model(actor, id, c, nil, nil)
}

// ModelStream observes provisional deltas from a newly authorized chat, never
// from a replay or other request. The returned view reflects committed state.
func (e *Engine) ModelStream(actor, id string, c ModelRequest, onDelta func(context.Context, string)) (View, error) {
	return e.model(actor, id, c, onDelta, nil)
}

// ModelToolStream also reports native observations after their journal commits.
func (e *Engine) ModelToolStream(actor, id string, c ModelRequest, onDelta func(context.Context, string), onTool func(context.Context, agent.Observation)) (View, error) {
	return e.model(actor, id, c, onDelta, onTool)
}

func (e *Engine) model(actor, id string, c ModelRequest, onDelta func(context.Context, string), onTool func(context.Context, agent.Observation)) (View, error) {
	if !operatorCommand(actor, policy.ModelInfer, id) {
		return View{}, policy.ErrDenied
	}
	if !e.beginWork() {
		return View{}, ErrStopping
	}
	defer e.endWork()
	if !c.valid() {
		return View{}, ErrInvalid
	}
	r := e.lookup(id)
	if r == nil {
		return View{}, ErrMissing
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fault != nil {
		return View{}, r.fault
	}
	if prior, used := r.modelCommands[command{actor, c.CommandID}]; used {
		if prior != c {
			return View{}, ErrConflict
		}
	} else {
		t := r.byID[c.TaskID]
		if t == nil {
			return View{}, ErrMissing
		}
		if !r.ownsStep(t, t.StepID) {
			return View{}, policy.ErrDenied
		}
		s := r.plan.Steps[t.StepID]
		intent, ok := r.modelIntent(t, s, actor, c)
		if !ok {
			return View{}, ErrConflict
		}
		if s.Chat && hasPrivateFind(s.Tools) && !findProfileAllowed() {
			return View{}, policy.ErrDenied
		}
		if err := e.commit(r, intent); err != nil {
			return View{}, err
		}
		if s.Chat && (onDelta != nil || onTool != nil) {
			m := t.model
			m.onDelta, m.onTool = onDelta, onTool
			defer func() { m.onDelta, m.onTool = nil, nil }()
		}
	}
	e.drainLocked(r)
	return e.commandView(r, r.fault)
}

func (r *run) modelIntent(t *task, s plan.Step, actor string, c ModelRequest) (change, bool) {
	if t.Phase != "model" || t.model.seq != c.Seq || t.Blocked() || !policy.RecordedOperator(actor, policy.ModelInfer) {
		return change{}, false
	}
	if locked := t.model.lockedBinding; locked != "" && c.Binding != locked {
		return change{}, false
	}
	if c.MaxTurns != s.MaxTurns || !validWorkspaceConsent(t, s, c.Workspace) {
		return change{}, false
	}
	if s.Type == "agent" {
		if t.model.agent.attempts >= s.MaxTurns || t.model.agent.promptTooLarge() {
			return change{}, false
		}
		return t.agentIntent(c, actor), true
	}
	intent := t.change("model.intent", Checkpoint{"waiting", s.ID, "infer"})
	intent.Model = &modelAttempt{Seq: c.Seq, Binding: c.Binding}
	intent.Actor, intent.CommandID = actor, c.CommandID
	return intent, true
}

func (c change) modelRequest() ModelRequest {
	return ModelRequest{TaskID: c.TaskID, Seq: c.Model.Seq, Binding: c.Model.Binding, CommandID: c.CommandID, MaxTurns: c.Model.MaxTurns, Workspace: c.Model.Workspace}
}

func (r *run) recordModelCommand(c change) {
	if r.modelCommands == nil {
		r.modelCommands = make(map[command]ModelRequest)
	}
	r.modelCommands[command{c.Actor, c.CommandID}] = c.modelRequest()
}

func (t *task) modelResult(s plan.Step, kind string, output *string, failure modelFailure) change {
	c := t.change(kind, Checkpoint{"waiting", s.ID, "model"})
	c.IntentSeq = t.model.intentSeq
	if kind == "model.completed" {
		c.To, c.Output = executable(s.NextStep), output
	} else {
		c.ModelReason, c.Error = failure, failure.warning()
		if kind == "model.uncertain" || t.model.lockedBinding != "" {
			c.Error += " " + modelUncertainWarning
		}
	}
	return c
}

func (r *run) expectedModel(t *task, s plan.Step, c change) (change, bool) {
	if s.Type != "model" {
		return change{}, false
	}
	if c.Kind == "model.intent" {
		if c.Model == nil {
			return change{}, false
		}
		request := c.modelRequest()
		if _, used := r.modelCommands[command{c.Actor, c.CommandID}]; !request.valid() || used {
			return change{}, false
		}
		return r.modelIntent(t, s, c.Actor, request)
	}
	// Stops may commit while an already claimed request is in flight. Its
	// outcome still belongs to that intent, but the stopped task cannot advance.
	if t.Phase != "infer" {
		return change{}, false
	}
	if c.Kind == "model.completed" {
		if c.Output == nil || len(*c.Output) == 0 || len(*c.Output) > model.MaxOutputBytes {
			return change{}, false
		}
		return t.modelResult(s, c.Kind, c.Output, ""), true
	}
	reason := c.ModelReason
	if reason.warning() == "" ||
		((reason == modelUnconfirmed || reason == modelOutputLimit) && c.Kind != "model.uncertain") ||
		(reason == modelStopped && (c.Kind != "model.paused" || !t.Blocked())) {
		return change{}, false
	}
	return t.modelResult(s, c.Kind, nil, reason), true
}

func (r *run) installModel(t *task, seq int, c change) {
	if c.Kind == "agent.requested" || t.model != nil && t.model.agent != nil {
		r.installAgent(t, seq, c)
		return
	}
	switch c.Kind {
	case "model.requested":
		t.model = &modelState{seq: seq}
	case "model.intent":
		r.recordModelCommand(c)
		t.model.attemptBinding, t.model.intentSeq, t.model.actor = c.Model.Binding, seq, c.Actor
	case "model.uncertain", "model.paused":
		binding := t.model.lockedBinding
		if c.Kind == "model.uncertain" {
			binding = t.model.attemptBinding
		}
		*t.model = modelState{seq: seq, lockedBinding: binding, warning: c.Error}
	case "model.completed":
		t.model, t.output = nil, c.Output
	default:
		if t.Phase != "model" && t.Phase != "infer" {
			t.model = nil
		}
	}
}

// Positive authorization here binds a live turn to its operator intent. The
// adapter must still enforce the current account, full binding and any
// inspection requirement against the final bytes before transmission.
func (e *Engine) modelDispatchPolicy(r *run, t *task, s plan.Step) policy.Decision {
	m := t.model
	if m.intentSeq <= 0 || !model.ValidBinding(m.attemptBinding) || !operatorCommand(m.actor, policy.ModelInfer, r.ID) {
		return policy.Decision{}
	}
	scope := r.taskScope(t)
	ref := scope.TaskRef
	ref.Step = s.ID
	return liveAuthorization(policy.ActingTask(scope), policy.ModelDispatch, policy.ModelTarget{
		TaskRef: ref, Account: s.Account, Model: s.Model, Binding: m.attemptBinding,
	})
}

func modelScopeFailure() modelFailure {
	profile, err := deployment.Current()
	if err != nil || profile == deployment.AirGapped {
		return modelDisabled
	}
	return modelUnauthorized
}

func (e *Engine) dispatchModelLocked(r *run, t *task, s plan.Step) {
	m := t.model
	kind := "model.paused"
	var failure modelFailure
	var output *string
	switch {
	case m.recovered:
		// The journal cannot distinguish a crash before the POST from one
		// after billing. Never authorize recovery I/O from an old intent.
		kind, failure = "model.uncertain", modelUnconfirmed
	case t.Blocked():
		failure = modelStopped
	case !e.modelDispatchPolicy(r, t, s).Allowed:
		failure = modelScopeFailure()
	default:
		out, err := e.inferModelLocked(r, t, s, s.Prompt)
		if err == ErrStopping {
			return
		}
		if err == context.Canceled && t.Blocked() {
			failure = modelStopped
		} else if err == nil {
			kind, output = "model.completed", &out.Text
		} else {
			failure = modelFailureReason(err)
			if errors.Is(err, model.ErrUncertain) {
				kind = "model.uncertain"
			}
		}
	}
	e.commit(r, t.modelResult(s, kind, output, failure))
}

func (e *Engine) inferModelLocked(r *run, t *task, s plan.Step, prompt string) (model.TextOutput, error) {
	defer e.expireLocked(r)
	ctx, ok := e.taskWorkLocked(r, t)
	if !ok {
		if e.life.ctx.Err() != nil {
			return model.TextOutput{}, ErrStopping
		}
		return model.TextOutput{}, context.Canceled
	}
	defer e.finishTaskWorkLocked(r, t)
	decision := e.modelDispatchPolicy(r, t, s)
	if !decision.Permits(policy.Approval | policy.Inspection) {
		return model.TextOutput{}, model.ErrAuth
	}
	m := t.model
	request := model.TextRequest{
		Account: s.Account, Model: s.Model, Binding: m.attemptBinding, Prompt: prompt,
		Chat:              s.Chat,
		RequireInspection: decision.Requires.Has(policy.Inspection),
		MaxOutputTokens:   r.outputTokenCap(t.attemptOrdinal),
		OnDelta:           m.onDelta,
	}
	if m.agent == nil {
		m.onDelta = nil
	}
	if a := m.agent; a != nil {
		request.Agent = &model.AgentContext{
			Goal: s.Prompt, History: a.history, Tools: s.Tools, Workspace: a.workspace,
			Protocol: r.plan.AgentProtocol, Turn: a.attempts, MaxTurns: s.MaxTurns,
		}
	}
	r.mu.Unlock()
	out, err := model.Infer(ctx, e.root, request)
	r.mu.Lock()
	return out, err
}
