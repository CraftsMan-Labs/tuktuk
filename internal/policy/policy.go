// Package policy separates live scoped authority from journal actor checks.
package policy

import (
	"errors"
	"slices"

	"tuktuk/internal/agent"
	"tuktuk/internal/connector"
	"tuktuk/internal/deployment"
	"tuktuk/internal/plan"
)

const Operator = "local-operator"

var ErrDenied = errors.New("operation denied")

type Operation string

const (
	RunStart        Operation = "run:start"
	ApprovalDecide  Operation = "approval:decide"
	SignalDeliver   Operation = "signal:deliver"
	TaskCancel      Operation = "task:cancel"
	EffectDispatch  Operation = "effect:dispatch"
	EffectResolve   Operation = "effect:resolve"
	EffectReview    Operation = "effect:review"
	EffectEdit      Operation = "effect:edit"
	ModelInfer      Operation = "model:infer"
	WorkspaceDecide Operation = "workspace:decide"
	AgentReview     Operation = "agent:review"

	ModelDispatch    Operation = "model:dispatch"
	WorkspacePrepare Operation = "workspace:prepare"
	WorkspaceApply   Operation = "workspace:apply"
)

type Requirements uint8

const (
	Approval Requirements = 1 << iota
	Inspection
)

func (r Requirements) Has(required Requirements) bool { return r&required == required }

type Decision struct {
	Allowed  bool
	Requires Requirements
}

func (d Decision) Permits(satisfied Requirements) bool {
	return d.Allowed && satisfied.Has(d.Requires)
}

// RecordedOperator recognizes actors and operations in the historical wire
// protocol. It must not change with deployment profiles or live grants.
func RecordedOperator(actor string, op Operation) bool {
	if actor == Operator {
		switch op {
		case RunStart, ApprovalDecide, SignalDeliver, TaskCancel, EffectDispatch, EffectResolve, EffectReview, EffectEdit, ModelInfer, WorkspaceDecide, AgentReview:
			return true
		}
	}
	return false
}

type actorKind uint8

const (
	operatorActor actorKind = iota + 1
	sourceActor
	taskActor
)

type Actor struct {
	kind  actorKind
	name  string
	route SourceScope
	task  TaskScope
}

// AuthenticatedOperator is for the existing local session boundary, not a
// credential verifier. An unknown name stays unauthorized.
func AuthenticatedOperator(name string) Actor { return Actor{kind: operatorActor, name: name} }

// SourceScope describes an authenticated route without its signing secret.
// Parent and Run narrow a callback to the original root task.
type SourceScope struct {
	Route       connector.Route
	Parent, Run string
}

func AuthenticatedSource(scope SourceScope) Actor { return Actor{kind: sourceActor, route: scope} }

type TaskRef struct{ Run, Task, Step string }

func (t TaskRef) valid() bool {
	return plan.ValidID(t.Run) && plan.ValidID(t.Task) && plan.ValidID(t.Step)
}

// TaskScope narrows the current grants to the committed task and pinned step.
// Binding is operator consent; it does not replace the current model or file
// grants enforced at the adapter boundary.
type TaskScope struct {
	TaskRef
	Action, Destination     string
	EffectReviewRequired    bool
	Account, Model, Binding string
	Tools                   []string
	Workspace               string
}

func ActingTask(scope TaskScope) Actor { return Actor{kind: taskActor, task: scope} }

type Resource interface{ resource() }

type StartTarget struct{ Source, Adapter, Plan, Event string }
type CommandTarget struct{ Run string }
type SignalTarget struct {
	TaskRef
	Source, Name, Key, Event, Parent string
}
type EffectTarget struct {
	TaskRef
	Action, Destination string
}
type ModelTarget struct {
	TaskRef
	Account, Model, Binding string
}
type WorkspaceTarget struct {
	TaskRef
	Workspace, Tool string
}

func (StartTarget) resource()     {}
func (CommandTarget) resource()   {}
func (SignalTarget) resource()    {}
func (EffectTarget) resource()    {}
func (ModelTarget) resource()     {}
func (WorkspaceTarget) resource() {}

type Request struct {
	Actor     Actor
	Operation Operation
	Resource  Resource
}

// Authorize checks scope and deployment; adapter-facing callers must also
// match current deployment grants and satisfy the returned controls before I/O.
func Authorize(profile deployment.Profile, q Request) Decision {
	switch profile {
	case deployment.Legacy, deployment.Connected, deployment.Restricted, deployment.AirGapped:
	default:
		return Decision{}
	}
	a, op := q.Actor, q.Operation
	switch a.kind {
	case operatorActor:
		if a.name != Operator {
			break
		}
		switch target := q.Resource.(type) {
		case StartTarget:
			return Decision{Allowed: op == RunStart && target.Plan != "" && target.Source == "" && target.Adapter == "" && target.Event == ""}
		case CommandTarget:
			switch op {
			case ApprovalDecide, SignalDeliver, TaskCancel, EffectResolve, EffectReview, EffectEdit, ModelInfer, WorkspaceDecide, AgentReview:
				return Decision{Allowed: target.Run != ""}
			}
		case SignalTarget:
			return Decision{Allowed: op == SignalDeliver && target.Run != "" && target.Task != "" &&
				target.Name != "" && target.Key != "" && target.Source == "" && target.Event == "" && target.Parent == ""}
		}
	case sourceActor:
		if profile != deployment.Legacy && profile != deployment.Connected {
			break
		}
		g := a.route
		if !g.Route.Valid() {
			break
		}
		switch target := q.Resource.(type) {
		case StartTarget:
			return Decision{Allowed: op == RunStart && target.Source == g.Route.Source &&
				target.Adapter == g.Route.Adapter && target.Plan == g.Route.PlanID &&
				target.Event == g.Route.Event && g.Run == "" && g.Parent == ""}
		case SignalTarget:
			c := g.Route.Callback
			return Decision{Allowed: op == SignalDeliver && c != nil && target.Source == g.Route.Source &&
				plan.ValidID(g.Run) && target.Run == g.Run && target.Task == g.Run &&
				plan.ValidID(g.Parent) && target.Parent == g.Parent && target.Event == c.Event && target.Name == c.Signal && target.Key == c.Key}
		}
	case taskActor:
		g := a.task
		if !g.TaskRef.valid() || profile == deployment.AirGapped {
			break
		}
		switch target := q.Resource.(type) {
		case EffectTarget:
			if op == EffectDispatch && target.TaskRef == g.TaskRef && target.Action != "" && target.Action == g.Action &&
				target.Destination != "" && target.Destination == g.Destination {
				d := Decision{Allowed: true}
				if g.EffectReviewRequired {
					d.Requires = Approval | Inspection
				}
				return d
			}
		case ModelTarget:
			if op == ModelDispatch && target.TaskRef == g.TaskRef && target.Account != "" && target.Account == g.Account &&
				target.Model != "" && target.Model == g.Model && target.Binding != "" && target.Binding == g.Binding {
				d := Decision{Allowed: true, Requires: Approval}
				if profile == deployment.Restricted {
					d.Requires |= Inspection
				}
				return d
			}
		case WorkspaceTarget:
			tool, ok := agent.ContractFor(target.Tool)
			if !ok || target.TaskRef != g.TaskRef ||
				g.Workspace == "" || target.Workspace != g.Workspace || !slices.Contains(g.Tools, target.Tool) {
				break
			}
			switch tool.Execution {
			case agent.WorkspaceRead, agent.WorkspaceEdit, agent.WorkspaceCheck:
			default:
				return Decision{}
			}
			if tool.Execution == agent.WorkspaceCheck && profile != deployment.Connected {
				break
			}
			if op == WorkspacePrepare {
				return Decision{Allowed: true, Requires: Approval}
			}
			if op == WorkspaceApply && (tool.Execution == agent.WorkspaceEdit || tool.Execution == agent.WorkspaceCheck) {
				return Decision{Allowed: true, Requires: Approval | Inspection}
			}
		}
	}
	return Decision{}
}
