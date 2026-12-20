package model

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"
)

type anthropicBlock struct {
	Type string  `json:"type"`
	Text *string `json:"text"`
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

func readAnthropicMessage(body io.Reader, configuredCap int) (string, error) {
	var msg anthropicMessage
	if err := readJSON(body, maxResponseBytes, &msg); errors.Is(err, ErrOutputLimit) {
		return "", outputLimit()
	} else if err != nil || msg.Type != "message" || msg.Role != "assistant" || !anthropicStop(msg.StopReason) {
		return "", ErrUncertain
	}
	if err := checkOutputTokens(msg.Usage, configuredCap); err != nil {
		return "", err
	}
	var text strings.Builder
	for _, block := range msg.Content {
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
	return completed(&text)
}

func readAnthropicStream(ctx context.Context, body io.Reader, configuredCap int, onDelta func(context.Context, string)) (string, error) {
	var text strings.Builder
	var block string
	var index int
	var started, stopped bool
	err := scanEvents(body, func(data []byte) (bool, error) {
		var event struct {
			Type    string           `json:"type"`
			Message anthropicMessage `json:"message"`
			Index   int              `json:"index"`
			Block   anthropicBlock   `json:"content_block"`
			Usage   jsontext.Value   `json:"usage"`
			Delta   struct {
				Type       string  `json:"type"`
				Text       *string `json:"text"`
				StopReason string  `json:"stop_reason"`
			} `json:"delta"`
		}
		if json.Unmarshal(data, &event) != nil || event.Type == "" || event.Type == "error" {
			return false, ErrUncertain
		}
		switch event.Type {
		case "ping":
			return false, nil
		case "message_start":
			if started || event.Message.Role != "assistant" || len(event.Message.Content) != 0 {
				return false, ErrUncertain
			}
			started = true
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
			if block != "" || event.Index != index {
				return false, ErrUncertain
			}
			block = event.Block.Type
			switch block {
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
			if block == "" || event.Index != index {
				return false, ErrUncertain
			}
			if block == "text" && event.Delta.Type != "citations_delta" {
				if event.Delta.Type != "text_delta" || event.Delta.Text == nil {
					return false, ErrUncertain
				}
				return false, appendDelta(ctx, &text, *event.Delta.Text, onDelta)
			}
		case "content_block_stop":
			if block == "" || event.Index != index {
				return false, ErrUncertain
			}
			block = ""
			index++
		case "message_delta":
			if block != "" || !anthropicStop(event.Delta.StopReason) {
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
	return completed(&text)
}
