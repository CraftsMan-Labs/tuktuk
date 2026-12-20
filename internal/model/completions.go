package model

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"
)

type completionRequest struct {
	Model         string                   `json:"model"`
	Messages      []turnInput              `json:"messages"`
	Stream        bool                     `json:"stream"`
	MaxTokens     int                      `json:"max_tokens"`
	StreamOptions *completionStreamOptions `json:"stream_options,omitzero"`
	Tools         jsontext.Value           `json:"tools,omitzero"`
}

type completionStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type completionCall struct {
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (c completionCall) valid(stream bool) bool {
	return (c.Index == nil && !stream || c.Index != nil && *c.Index == 0) &&
		(c.Type == "" || c.Type == "function")
}

type completionPart struct {
	turnInput
	Calls  []completionCall `json:"tool_calls"`
	Legacy *struct{}        `json:"function_call"`
}

type completion struct {
	Choices []struct {
		Index        int            `json:"index"`
		Message      completionPart `json:"message"`
		Delta        completionPart `json:"delta"`
		FinishReason string         `json:"finish_reason"`
	} `json:"choices"`
	Usage jsontext.Value `json:"usage"`
	Error *wireError     `json:"error"`
}

func (c completion) valid(cap int) bool {
	var usage struct {
		Tokens int `json:"completion_tokens"`
	}
	return c.Error == nil && (c.Usage == nil || json.Unmarshal(c.Usage, &usage) == nil) &&
		usage.Tokens >= 0 && (cap == 0 || usage.Tokens <= cap) &&
		(len(c.Choices) == 0 || len(c.Choices) == 1 && c.Choices[0].Index == 0)
}

func readCompletion(body io.Reader, search bool, configuredCap int, usage *usageSample) (string, error) {
	var c completion
	if err := readJSON(body, maxResponseBytes, &c); errors.Is(err, ErrOutputLimit) {
		return "", outputLimit()
	} else if err != nil {
		return "", ErrUncertain
	}
	usage.capture(c.Usage, usageCompletions)
	if !c.valid(configuredCap) || len(c.Choices) != 1 {
		return "", ErrUncertain
	}
	choice := c.Choices[0]
	if choice.Message.Role != "assistant" || choice.Message.Legacy != nil ||
		choice.Delta.Legacy != nil || len(choice.Delta.Calls) != 0 {
		return "", ErrUncertain
	}
	if len(choice.Message.Content) > MaxOutputBytes {
		return "", outputLimit()
	}
	switch choice.FinishReason {
	case "tool_calls":
		if search && len(choice.Message.Calls) == 1 {
			call := choice.Message.Calls[0]
			if call.valid(false) {
				return searchProposal(call.Function.Name, []byte(call.Function.Arguments))
			}
		}
	case "stop":
		if len(choice.Message.Calls) == 0 && choice.Message.Content != "" {
			return choice.Message.Content, nil
		}
	}
	return "", ErrUncertain
}

func readCompletionStream(ctx context.Context, body io.Reader, search bool, configuredCap int, onDelta func(context.Context, string), usage *usageSample) (string, error) {
	var name, arguments, text strings.Builder
	var callID, finish string
	var seenCall bool
	err := scanEvents(body, func(data []byte) (bool, error) {
		if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
			if finish == "" {
				return false, ErrUncertain
			}
			return true, nil
		}
		var c completion
		if json.Unmarshal(data, &c) != nil {
			return false, ErrUncertain
		}
		usage.capture(c.Usage, usageCompletions)
		if !c.valid(configuredCap) || c.Choices == nil {
			return false, ErrUncertain
		}
		if len(c.Choices) == 0 { // Usage-only chunk.
			return false, nil
		}
		choice := c.Choices[0]
		if finish != "" || choice.Delta.Role != "" && choice.Delta.Role != "assistant" ||
			choice.Delta.Legacy != nil || choice.Message.Legacy != nil || len(choice.Message.Calls) != 0 {
			return false, ErrUncertain
		}
		if len(choice.Delta.Calls) != 0 {
			call := choice.Delta.Calls[0]
			if !search || len(choice.Delta.Calls) != 1 || !call.valid(true) ||
				callID != "" && call.ID != "" && callID != call.ID ||
				len(call.Function.Name) > len(findPathTool)-name.Len() ||
				len(call.Function.Arguments) > maxFindArgs-arguments.Len() {
				return false, ErrUncertain
			}
			seenCall = true
			if call.ID != "" {
				callID = call.ID
			}
			name.WriteString(call.Function.Name)
			arguments.WriteString(call.Function.Arguments)
		}
		switch choice.FinishReason {
		case "":
		case "stop":
			if seenCall {
				return false, ErrUncertain
			}
		case "tool_calls":
			if !seenCall {
				return false, ErrUncertain
			}
		default:
			return false, ErrUncertain
		}
		finish = choice.FinishReason
		return false, appendDelta(ctx, &text, choice.Delta.Content, onDelta)
	})
	if err != nil {
		return "", err
	}
	if finish == "tool_calls" {
		return searchProposal(name.String(), []byte(arguments.String()))
	}
	return completed(&text)
}
