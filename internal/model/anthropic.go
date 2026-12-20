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

type anthropicBlock struct {
	Type  string         `json:"type"`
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

func readAnthropicMessage(body io.Reader, search bool, configuredCap int, usage *usageSample) (string, error) {
	var msg anthropicMessage
	if err := readJSON(body, maxResponseBytes, &msg); errors.Is(err, ErrOutputLimit) {
		return "", outputLimit()
	} else if err != nil {
		return "", ErrUncertain
	}
	if msg.Type != "message" || msg.Role != "assistant" {
		return "", ErrUncertain
	}
	usage.capture(msg.Usage, usageAnthropic)
	if !anthropicStop(msg.StopReason) && !(search && msg.StopReason == "tool_use") {
		return "", ErrUncertain
	}
	if err := checkOutputTokens(msg.Usage, configuredCap); err != nil {
		return "", err
	}
	var text strings.Builder
	var call *anthropicBlock
	for i := range msg.Content {
		block := &msg.Content[i]
		if block.Type == "tool_use" {
			if msg.StopReason != "tool_use" || call != nil {
				return "", ErrUncertain
			}
			call = block
			continue
		}
		if block.Type == "thinking" || block.Type == "redacted_thinking" {
			continue
		}
		if block.Type != "text" || block.Text == nil {
			return "", ErrUncertain
		}
		if len(*block.Text) > MaxOutputBytes-text.Len() {
			return "", outputLimit()
		}
		text.WriteString(*block.Text)
	}
	if msg.StopReason == "tool_use" {
		if call == nil {
			return "", ErrUncertain
		}
		return searchProposal(call.Name, call.Input)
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

func readAnthropicStream(ctx context.Context, body io.Reader, search bool, configuredCap int, onDelta func(context.Context, string), usage *usageSample) (string, error) {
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
				event.Message.Role != "assistant" || len(event.Message.Content) != 0 {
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
				if !search || call != nil || event.Block.Name != findPathTool || len(event.Block.Input) > maxFindArgs {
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
					len(*event.Delta.Partial) > maxFindArgs-args.Len() {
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
		return "", err
	}
	if call != nil {
		if args.Len() != 0 {
			// Anthropic starts streamed tool input with an empty object. Do
			// not accept two different inputs for a single proposal.
			input := bytes.TrimSpace(call.Input)
			if len(input) != 0 && (len(input) < 2 || input[0] != '{' ||
				input[len(input)-1] != '}' || len(bytes.TrimSpace(input[1:len(input)-1])) != 0) {
				return "", ErrUncertain
			}
			return searchProposal(call.Name, []byte(args.String()))
		}
		return searchProposal(call.Name, call.Input)
	}
	return completed(&text)
}
