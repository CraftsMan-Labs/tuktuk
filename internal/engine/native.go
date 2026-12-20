package engine

import (
	"errors"
	"slices"
	"strings"

	"tuktuk/internal/agent"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
)

var errNativeReply = errors.New("invalid native agent reply")

func (t *task) validNativeCall(s plan.Step, o agent.Observation) bool {
	return o.Feedback == "" && slices.Contains(s.Tools, o.Tool) && agent.ValidNativeInput(o.Tool, o.Input) &&
		agent.ValidCallID(o.CallID) && !slices.ContainsFunc(t.model.agent.history, func(prior agent.Observation) bool {
		return prior.CallID == o.CallID
	})
}

func (t *task) nativeReply(s plan.Step, out model.TextOutput, tools []string) (string, *agent.Observation, error) {
	o := out.Call
	if o == nil {
		if strings.TrimSpace(out.Text) == "" || len(out.Text) > model.MaxOutputBytes {
			return "", nil, errNativeReply
		}
		return out.Text, nil, nil
	}
	if !slices.Contains(tools, o.Tool) {
		return "", nil, agent.ErrToolNotAllowed
	}
	if out.Text != "" || o.Result != "" || !t.validNativeCall(s, *o) {
		return "", nil, errNativeReply
	}
	if o.Tool == privateFindTool || workspaceRead(o.Tool) {
		return "", o, nil
	}
	observation, err := agent.Observe(o.Tool, o.Input, tools)
	if err == nil {
		observation.CallID = o.CallID
	}
	return "", observation, err
}
