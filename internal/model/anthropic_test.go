package model

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const anthropicReply = `{"type":"message","role":"assistant","stop_reason":"end_turn","usage":{"output_tokens":5},"content":[{"type":"thinking","thinking":"hidden"},{"type":"text","text":"one"},{"type":"text","text":" two"}]}`

func TestAnthropicMessages(t *testing.T) {
	for _, base := range []string{"https://gateway.example/prefix", "https://gateway.example/prefix/v1/"} {
		root := testRoot(t)
		if err := AddCustom(root, "gateway", base, []string{"org/model"}, "anthropic", func() (string, error) {
			return "test-anthropic-key", nil
		}); err != nil {
			t.Fatal(err)
		}
		posts := 0
		s := service{transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			posts++
			if r.Method != "POST" || r.URL.String() != "https://gateway.example/prefix/v1/messages" ||
				r.Header.Get("X-Api-Key") != "test-anthropic-key" || r.Header.Get("Authorization") != "" || r.Header.Get("Anthropic-Version") != "2023-06-01" {
				t.Fatal("wrong destination or credentials")
			}
			var req completionRequest
			if json.UnmarshalRead(r.Body, &req, json.RejectUnknownMembers(true)) != nil || req.Model != "org/model" || req.MaxTokens != 10 {
				t.Fatal("wrong Messages payload")
			}
			if req.Stream {
				if !slices.Equal(req.Messages, []turnInput{{"user", "first"}, {"assistant", "answer"}, {"user", "next"}}) {
					t.Fatal("wrong chat roles")
				}
				res, err := wireResponse(200, anthropicEvents)
				res.Header = http.Header{"Content-Type": {"text/event-stream; charset=utf-8"}}
				return res, err
			}
			if !slices.Equal(req.Messages, []turnInput{{"user", "hello"}}) {
				t.Fatal("wrong workflow prompt")
			}
			return wireResponse(200, anthropicReply)
		})}
		accounts, err := s.list(t.Context(), root)
		if err != nil || len(accounts) != 1 || posts != 0 || accounts[0].Status != "ready" {
			t.Fatal("unexpected catalog", err)
		}
		in := TextRequest{Account: "gateway", Model: "org/model", Prompt: "hello", Binding: accounts[0].Binding, MaxOutputTokens: 10}
		if out, err := s.infer(t.Context(), root, in); err != nil || out.Text != "one two" {
			t.Fatal(out, err)
		}
		var deltas string
		in.Chat, in.Prompt = true, `["first","answer","next"]`
		in.OnDelta = func(_ context.Context, delta string) { deltas += delta }
		if out, err := s.infer(t.Context(), root, in); err != nil || out.Text != "one two" || deltas != out.Text || posts != 2 {
			t.Fatal(out, deltas, err)
		}
	}
}

const anthropicEvents = `event: message_start
data: {"type":"message_start","message":{"type":"message","role":"assistant","content":[]}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hidden"}}

data: {"type":"content_block_stop","index":0}

data: {"type":"ping"}

data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":"one"}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":" two"}}

data: {"type":"content_block_stop","index":1}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}

data: {"type":"message_stop"}

`

func TestAnthropicIncompleteOrOverBudget(t *testing.T) {
	for _, body := range []string{
		strings.Replace(anthropicEvents, "end_turn", "max_tokens", 1),
		strings.Replace(anthropicEvents, `"output_tokens":5`, `"output_tokens":11`, 1),
		strings.Split(anthropicEvents, `data: {"type":"message_stop"}`)[0],
		strings.Replace(anthropicEvents, `"message_stop"`, `"error","error":{"message":"private"}`, 1),
		strings.Replace(anthropicEvents, `"index":1`, `"index":2`, 1),
	} {
		out, err := readAnthropicStream(t.Context(), strings.NewReader(body), nil, 10, nil, nil)
		if out != (TextOutput{}) || !errors.Is(err, ErrUncertain) || strings.Contains(err.Error(), "private") {
			t.Fatal("unsafe stream outcome", out, err)
		}
	}
	for _, body := range []string{anthropicReply, strings.Replace(anthropicReply, "end_turn", "tool_use", 1)} {
		cap := 4
		if strings.Contains(body, "tool_use") {
			cap = 10
		}
		if out, err := readAnthropicMessage(strings.NewReader(body), nil, cap, nil); out != (TextOutput{}) || !errors.Is(err, ErrUncertain) {
			t.Fatal("unsafe message outcome", out, err)
		}
	}
}
