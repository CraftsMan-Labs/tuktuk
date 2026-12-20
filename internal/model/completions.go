package model

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"
)

type completionRequest struct {
	Model     string      `json:"model"`
	Messages  []turnInput `json:"messages"`
	Stream    bool        `json:"stream"`
	MaxTokens int         `json:"max_tokens"`
}

type completion struct {
	Choices []struct {
		Index        int       `json:"index"`
		Message      turnInput `json:"message"`
		Delta        turnInput `json:"delta"`
		FinishReason string    `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		Tokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *wireError `json:"error"`
}

func (c completion) valid(cap int) bool {
	return c.Error == nil && c.Usage.Tokens >= 0 && (cap == 0 || c.Usage.Tokens <= cap) &&
		(len(c.Choices) == 0 || len(c.Choices) == 1 && c.Choices[0].Index == 0)
}

func readCompletion(body io.Reader, configuredCap int) (string, error) {
	var c completion
	if err := readJSON(body, maxResponseBytes, &c); errors.Is(err, ErrOutputLimit) {
		return "", outputLimit()
	} else if err != nil || !c.valid(configuredCap) || len(c.Choices) != 1 {
		return "", ErrUncertain
	}
	choice := c.Choices[0]
	if choice.FinishReason != "stop" || choice.Message.Role != "assistant" || choice.Message.Content == "" {
		return "", ErrUncertain
	}
	if len(choice.Message.Content) > MaxOutputBytes {
		return "", outputLimit()
	}
	return choice.Message.Content, nil
}

func readCompletionStream(ctx context.Context, body io.Reader, configuredCap int, onDelta func(context.Context, string)) (string, error) {
	var text strings.Builder
	stopped := false
	err := scanEvents(body, func(data []byte) (bool, error) {
		if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
			if !stopped {
				return false, ErrUncertain
			}
			return true, nil
		}
		var c completion
		if json.Unmarshal(data, &c) != nil || !c.valid(configuredCap) || c.Choices == nil {
			return false, ErrUncertain
		}
		if len(c.Choices) == 0 { // Usage-only chunk.
			return false, nil
		}
		choice := c.Choices[0]
		if stopped || choice.Delta.Role != "" && choice.Delta.Role != "assistant" ||
			choice.FinishReason != "" && choice.FinishReason != "stop" {
			return false, ErrUncertain
		}
		stopped = choice.FinishReason == "stop"
		return false, appendDelta(ctx, &text, choice.Delta.Content, onDelta)
	})
	if err != nil {
		return "", err
	}
	return completed(&text)
}
