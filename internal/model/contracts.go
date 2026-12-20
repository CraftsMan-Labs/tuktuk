package model

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"tuktuk/internal/agent"
	"tuktuk/internal/plan"
)

// TextRequest submits exactly one turn to the named approved account/model.
// Workflows carry their pinned text protocol. Native chat carries the original
// encoded conversation and a separate history of correlated tool calls.
type TextRequest struct {
	Account, Model, Binding, Prompt string
	Chat                            bool
	Agent                           *AgentContext
	RequireInspection               bool
	MaxOutputTokens                 int // Zero keeps the provider default for this adapter.
	// OnDelta observes provisional text synchronously, within the inference deadline.
	// It is used only for chat, and cannot authorize or complete the turn.
	OnDelta func(context.Context, string)
}

type AgentContext struct {
	Goal      string
	History   []agent.Observation
	Tools     []string
	Workspace string
	Protocol  agent.Protocol
	Turn      int
	MaxTurns  int
}

type TextOutput struct {
	Text string
	Call *agent.Observation
}

type contractID struct {
	kind    string
	version uint8
}

var textV1 = contractID{"text", 1}

var (
	errContract       = errors.New("unsupported model contract")
	errContractInput  = errors.New("invalid model contract input")
	errContractOutput = errors.New("invalid model contract output")
)

// Only compiled-in adapters are registered. Resolving a contract does not
// authorize execution. The text adapter still enforces the deployment policy,
// account/model grant, exact approval binding and applicable inspection rules.
type adapter func(context.Context, service, *os.Root, any) (any, error)
type adapters map[contractID]adapter

var builtInAdapters = adapters{
	textV1: bindAdapter(validateTextInput, service.inferText, validateTextOutput),
}

func bindAdapter[I, O any](checkInput func(I) error, run func(service, context.Context, *os.Root, I) (O, error), checkOutput func(O) error) adapter {
	return func(ctx context.Context, s service, root *os.Root, raw any) (any, error) {
		input, ok := raw.(I)
		if !ok {
			return nil, errContractInput
		}
		if err := checkInput(input); err != nil {
			return nil, err
		}
		output, err := run(s, ctx, root, input)
		if err != nil {
			return nil, err
		}
		if err := checkOutput(output); err != nil {
			return nil, err
		}
		return output, nil
	}
}

func (a adapters) invoke(ctx context.Context, s service, root *os.Root, id contractID, input any) (any, error) {
	run, ok := a[id]
	if !ok {
		return nil, errContract
	}
	if ctx.Err() != nil {
		return nil, ErrUnavailable
	}
	return run(ctx, s, root, input)
}

// Infer runs the built-in text/v1 contract. Provider request formatting and
// response parsing are confined to the adapter.
func Infer(ctx context.Context, root *os.Root, input TextRequest) (TextOutput, error) {
	return providers.infer(ctx, root, input)
}

func (s service) infer(ctx context.Context, root *os.Root, input TextRequest) (TextOutput, error) {
	output, err := builtInAdapters.invoke(ctx, s, root, textV1, input)
	if err != nil {
		return TextOutput{}, err
	}
	out, ok := output.(TextOutput)
	if !ok {
		return TextOutput{}, invalidTextOutput()
	}
	return out, nil
}

func validateTextInput(input TextRequest) error {
	if !ValidBinding(input.Binding) {
		return ErrBinding
	}
	if !plan.ValidID(input.Account) || !plan.ValidModelName(input.Model) {
		return ErrNotAllowed
	}
	if !validPrompt(input.Prompt, plan.MaxModelPromptBytes) {
		return errContractInput
	}
	if input.MaxOutputTokens < 0 || input.MaxOutputTokens > maxOutputTokens {
		return ErrTokenCap
	}
	a := input.Agent
	if a == nil {
		return nil
	}
	if input.Chat {
		return validateNativeContext(input)
	}
	if !validPrompt(a.Goal, agent.MaxGoalBytes) || len(a.History) >= agent.MaxTurns {
		return errContractInput
	}
	if !agent.ValidTools(a.Tools) {
		return ErrNotAllowed
	}
	for _, o := range a.History {
		if o.Tool == "answer" {
			// A returned draft is context, not a callable tool.
			if !validPrompt(o.Input, MaxOutputBytes) || !agent.ValidFeedback(o.Feedback) {
				return errContractInput
			}
		} else {
			if !slices.Contains(a.Tools, o.Tool) {
				return ErrNotAllowed
			}
			if len(o.Input) > agent.MaxInputBytes || !utf8.ValidString(o.Input) || (o.Feedback != "" && !agent.ValidFeedback(o.Feedback)) {
				return errContractInput
			}
		}
		if o.CallID != "" || len(o.Result) > MaxOutputBytes || !utf8.ValidString(o.Result) {
			return errContractInput
		}
	}
	return nil
}

func validPrompt(text string, limit int) bool {
	return len(text) <= limit && utf8.ValidString(text) && strings.TrimSpace(text) != ""
}

func validateTextOutput(output TextOutput) error {
	if o := output.Call; o != nil {
		if output.Text != "" || o.Result != "" || o.Feedback != "" ||
			!agent.ValidCallID(o.CallID) || !agent.ValidNativeInput(o.Tool, o.Input) {
			return invalidTextOutput()
		}
		return nil
	}
	if len(output.Text) > MaxOutputBytes {
		return outputLimit()
	}
	if output.Text == "" || !utf8.ValidString(output.Text) {
		return invalidTextOutput()
	}
	return nil
}

func invalidTextOutput() error { return fmt.Errorf("%w: %w", ErrUncertain, errContractOutput) }
