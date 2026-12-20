package model

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"

	"tuktuk/internal/agent"
)

type anthropicRequest struct {
	Model      string               `json:"model"`
	Messages   any                  `json:"messages"`
	System     string               `json:"system,omitempty"`
	Stream     bool                 `json:"stream"`
	MaxTokens  int                  `json:"max_tokens"`
	Tools      []wireTool           `json:"tools,omitempty"`
	ToolChoice *anthropicToolChoice `json:"tool_choice,omitempty"`
}

type anthropicToolChoice struct {
	Type            string `json:"type"`
	DisableParallel bool   `json:"disable_parallel_tool_use"`
}

type anthropicHistoryMessage struct {
	Role    string                  `json:"role"`
	Content []anthropicHistoryBlock `json:"content"`
}

type anthropicHistoryBlock struct {
	Type      string         `json:"type"`
	ID        string         `json:"id,omitempty"`
	Name      string         `json:"name,omitempty"`
	Input     jsontext.Value `json:"input,omitempty"`
	ToolUseID string         `json:"tool_use_id,omitempty"`
	Content   *string        `json:"content,omitzero"`
}

type anthropicBlock struct {
	Type  string         `json:"type"`
	ID    string         `json:"id"`
	Text  *string        `json:"text"`
	Name  string         `json:"name"`
	Input jsontext.Value `json:"input"`
}

type anthropicMessage struct {
	Type       string           `json:"type"`
	Role       string           `json:"role"`
	Content    []anthropicBlock `json:"content"`
	StopReason string           `json:"stop_reason"`
	Usage      jsontext.Value   `json:"usage"`
}

func anthropicStop(reason string) bool {
	return reason == "end_turn" || reason == "stop_sequence"
}

func readAnthropicMessage(body io.Reader, calls *nativeTurn, configuredCap int, usage *usageSample) (TextOutput, error) {
	var msg anthropicMessage
	if err := readJSON(body, maxResponseBytes, &msg); errors.Is(err, ErrOutputLimit) {
		return TextOutput{}, outputLimit()
	} else if err != nil {
		return TextOutput{}, ErrUncertain
	}
	if msg.Type != "message" || msg.Role != "assistant" {
		return TextOutput{}, ErrUncertain
	}
	usage.capture(msg.Usage, usageAnthropic)
	if !anthropicStop(msg.StopReason) && msg.StopReason != "tool_use" {
		return TextOutput{}, ErrUncertain
	}
	if err := checkOutputTokens(msg.Usage, configuredCap); err != nil {
		return TextOutput{}, err
	}
	var text strings.Builder
	var call *anthropicBlock
	for i := range msg.Content {
		block := &msg.Content[i]
		if block.Type == "tool_use" {
			if msg.StopReason != "tool_use" || call != nil {
				return TextOutput{}, ErrUncertain
			}
			call = block
			continue
		}
		if block.Type == "thinking" || block.Type == "redacted_thinking" {
			continue
		}
		if block.Type != "text" || block.Text == nil {
			return TextOutput{}, ErrUncertain
		}
		if len(*block.Text) > MaxOutputBytes-text.Len() {
			return TextOutput{}, outputLimit()
		}
		text.WriteString(*block.Text)
	}
	if msg.StopReason == "tool_use" {
		if call == nil {
			return TextOutput{}, ErrUncertain
		}
		return calls.parseCall(call.ID, call.Name, call.Input)
	}
	return completed(&text)
}

func anthropicBlockIndex(got *int, want int, block string) bool {
	if got != nil {
		return *got == want
	}
	// Some compatible providers omit the first non-tool block's zero index.
	return want == 0 && block != "tool_use"
}

func readAnthropicStream(ctx context.Context, body io.Reader, calls *nativeTurn, configuredCap int, onDelta func(context.Context, string), usage *usageSample) (TextOutput, error) {
	var call *anthropicBlock
	var args strings.Builder
	var text strings.Builder
	var block string
	var index int
	var started, stopped bool
	err := scanEvents(body, func(data []byte) (bool, error) {
		var event struct {
			Type    string           `json:"type"`
			Message anthropicMessage `json:"message"`
			Index   *int             `json:"index"`
			Block   anthropicBlock   `json:"content_block"`
			Usage   jsontext.Value   `json:"usage"`
			Delta   struct {
				Type       string  `json:"type"`
				Text       *string `json:"text"`
				StopReason string  `json:"stop_reason"`
				Partial    *string `json:"partial_json"`
			} `json:"delta"`
		}
		if json.Unmarshal(data, &event) != nil || event.Type == "" || event.Type == "error" {
			return false, ErrUncertain
		}
		switch event.Type {
		case "ping":
			return false, nil
		case "message_start":
			if started || event.Message.Type != "" && event.Message.Type != "message" ||
				event.Message.Role != "assistant" || len(event.Message.Content) != 0 || event.Message.StopReason != "" {
				return false, ErrUncertain
			}
			started = true
			usage.capture(event.Message.Usage, usageAnthropicStart)
			return false, checkOutputTokens(event.Message.Usage, configuredCap)
		case "message_stop":
			if !stopped {
				return false, ErrUncertain
			}
			return true, nil
		}
		if !started || stopped {
			return false, ErrUncertain
		}
		switch event.Type {
		case "content_block_start":
			if block != "" || !anthropicBlockIndex(event.Index, index, event.Block.Type) {
				return false, ErrUncertain
			}
			block = event.Block.Type
			switch block {
			case "tool_use":
				if !calls.offers(event.Block.Name) {
					return false, errUnsolicitedCall
				}
				if call != nil || !agent.ValidCallID(event.Block.ID) || len(event.Block.Input) > maxNativeArgs {
					return false, ErrUncertain
				}
				call = &event.Block
			case "text":
				if event.Block.Text != nil {
					return false, appendDelta(ctx, &text, *event.Block.Text, onDelta)
				}
			case "thinking", "redacted_thinking":
				// Never forward reasoning or signatures to the chat transcript.
			default:
				return false, ErrUncertain
			}
		case "content_block_delta":
			if block == "" || !anthropicBlockIndex(event.Index, index, block) {
				return false, ErrUncertain
			}
			switch block {
			case "tool_use":
				if event.Delta.Type != "input_json_delta" || event.Delta.Partial == nil ||
					len(*event.Delta.Partial) > maxNativeArgs-args.Len() {
					return false, ErrUncertain
				}
				args.WriteString(*event.Delta.Partial)
			case "text":
				if event.Delta.Type != "citations_delta" {
					if event.Delta.Type != "text_delta" || event.Delta.Text == nil {
						return false, ErrUncertain
					}
					return false, appendDelta(ctx, &text, *event.Delta.Text, onDelta)
				}
			default:
				if event.Delta.Type == "input_json_delta" {
					return false, ErrUncertain
				}
			}
		case "content_block_stop":
			if block == "" || !anthropicBlockIndex(event.Index, index, block) {
				return false, ErrUncertain
			}
			block = ""
			index++
		case "message_delta":
			usage.capture(event.Usage, usageAnthropic)
			if block != "" || (call == nil && !anthropicStop(event.Delta.StopReason)) || (call != nil && event.Delta.StopReason != "tool_use") {
				return false, ErrUncertain
			}
			stopped = true
			return false, checkOutputTokens(event.Usage, configuredCap)
		}
		return false, nil
	})
	if err != nil {
		return TextOutput{}, err
	}
	if call != nil {
		if args.Len() != 0 {
			// A streamed tool-use block starts with an empty input object.
			var initial map[string]jsontext.Value
			if json.Unmarshal(call.Input, &initial) != nil || initial == nil || len(initial) != 0 {
				return TextOutput{}, ErrUncertain
			}
			return calls.parseCall(call.ID, call.Name, []byte(args.String()))
		}
		return calls.parseCall(call.ID, call.Name, call.Input)
	}
	return completed(&text)
}
