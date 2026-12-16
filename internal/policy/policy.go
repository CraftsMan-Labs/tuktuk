// Package policy defines the grants of the single authenticated local operator.
package policy

import "errors"

const Operator = "local-operator"

var ErrDenied = errors.New("operation denied")

type Decision struct{ Allowed bool }

func Check(actor, operation, resource string) Decision {
	if actor == Operator && resource != "" {
		switch operation {
		case "run:start", "approval:decide", "signal:deliver", "task:cancel", "effect:dispatch", "effect:resolve", "effect:review", "effect:edit", "model:infer", "workspace:decide", "agent:review":
			return Decision{Allowed: true}
		}
	}
	return Decision{}
}
