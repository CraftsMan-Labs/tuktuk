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

func TestCustomAccountRouting(t *testing.T) {
	root := testRoot(t)
	key := func() (string, error) { return "synthetic-chat-key", nil }
	if err := AddCustom(root, "gateway", "https://gateway.example/api/v1/", []string{"org/demo:latest", "alpha"}, "custom", key); err != nil {
		t.Fatal(err)
	}
	if err := AddCustom(root, "other", "http://127.0.0.1:9000/v1", []string{"demo"}, "custom-responses", func() (string, error) {
		return "synthetic-responses-key", nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := AddCustom(root, "gateway", "https://different.example", []string{"demo"}, "custom", key); err == nil {
		t.Fatal("overwrote existing account")
	}
	info, err := root.Stat(configName)
	if err != nil || info.Mode() != 0600 {
		t.Fatal("not a private config", err)
	}
	posts := 0
	s := service{transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		posts++
		switch r.Method + " " + r.URL.String() {
		case "POST https://gateway.example/api/v1/chat/completions":
			var req completionRequest
			if r.Header.Get("Authorization") != "Bearer synthetic-chat-key" || json.UnmarshalRead(r.Body, &req, json.RejectUnknownMembers(true)) != nil ||
				req.Model != "org/demo:latest" || req.MaxTokens != 10 || !slices.Equal(req.Messages, []turnInput{{"user", "first"}, {"assistant", "reply"}, {"user", "next"}}) {
				t.Fatal("wrong chat credential, model, budget or history")
			}
			if !req.Stream {
				return wireResponse(200, `{"choices":[{"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}]}`)
			}
			res, err := wireResponse(200, completionDelta+completionStop+completionDone)
			res.Header = http.Header{"Content-Type": {"text/event-stream"}}
			return res, err
		case "POST http://127.0.0.1:9000/v1/responses":
			if r.Header.Get("Authorization") != "Bearer synthetic-responses-key" {
				t.Fatal("wrong Responses credential")
			}
			assertTurn(t, r.Body, false)
			return wireResponse(200, localTurn)
		default:
			t.Fatal("unexpected provider request")
			return nil, ErrUnavailable
		}
	})}
	list, err := s.list(t.Context(), root)
	if err != nil || len(list) != 2 || !slices.Equal(list[0].Models, []string{"alpha", "org/demo:latest"}) || posts != 0 {
		t.Fatal(list, err)
	}
	if public, err := json.Marshal(list); err != nil || strings.Contains(string(public), "synthetic-") {
		t.Fatal("public catalog exposed a credential", err)
	}
	in := TextRequest{Account: "gateway", Model: "org/demo:latest", Binding: list[0].Binding, MaxOutputTokens: 10, Chat: true, Prompt: `["first","reply","next"]`}
	if out, err := s.infer(t.Context(), root, in); err != nil || out.Text != "answer" {
		t.Fatal(out, err)
	}
	var deltas string
	in.OnDelta = func(_ context.Context, text string) { deltas += text }
	if out, err := s.infer(t.Context(), root, in); err != nil || out.Text != "stream" || deltas != out.Text {
		t.Fatal(out, deltas, err)
	}
	if out, err := s.infer(t.Context(), root, TextRequest{Account: "other", Model: "demo", Binding: list[1].Binding, Prompt: "Static\ninput only!"}); err != nil || out.Text != " local greeting\n" {
		t.Fatal(out, err)
	}
	c, err := load(root)
	if err != nil {
		t.Fatal(err)
	}
	original := c.Accounts["gateway"]
	for _, change := range []string{"key", "url", "mode"} {
		g := original
		switch change {
		case "key":
			g.Key = "different-key"
		case "url":
			g.URL = "https://different.example/v1"
		case "mode":
			g.Mode = "custom-responses"
		}
		c.Accounts["gateway"] = g
		writeConfig(t, root, *c)
		if _, err := s.infer(t.Context(), root, in); !errors.Is(err, ErrBinding) || posts != 3 {
			t.Fatal("stale approval accepted after change", change, err)
		}
	}
}

const (
	completionDelta = `data: {"choices":[{"delta":{"content":"stream"},"finish_reason":null}]}` + "\n\n"
	completionStop  = `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	completionDone  = "data: [DONE]\n\n"
)

func TestCustomCompletionRejectsPartialOutput(t *testing.T) {
	for _, tail := range []string{completionDone, completionStop,
		strings.Replace(completionStop, "stop", "length", 1) + completionDone,
		completionStop + `data: {"choices":[],"usage":{"completion_tokens":11}}` + "\n\n" + completionDone,
		completionStop + completionDelta + completionDone} {
		out, err := readCompletionStream(t.Context(), strings.NewReader(completionDelta+tail), nil, 10, nil, nil)
		if out != (TextOutput{}) || !errors.Is(err, ErrUncertain) {
			t.Fatal("accepted partial stream", tail, out, err)
		}
	}
	for _, body := range []string{
		`{"choices":[{"message":{"role":"assistant","content":"partial"},"finish_reason":"length"}]}`,
		`{"choices":[{"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}],"usage":{"completion_tokens":11}}`,
	} {
		if out, err := readCompletion(strings.NewReader(body), nil, 10, nil); out != (TextOutput{}) || !errors.Is(err, ErrUncertain) {
			t.Fatal("accepted incomplete or over-budget answer", out, err)
		}
	}
}

func TestCustomAccountPolicy(t *testing.T) {
	root := testRoot(t)
	key := func() (string, error) { return "test-key", nil }
	for _, base := range []string{"", "http://remote.example/v1", "https://user@host/v1", "https://host/v1?key=x", "https://host/#x", "https://host:65536", "https://host/../v1", "https:///v1"} {
		if err := AddCustom(root, "gateway", base, []string{"demo"}, "custom", key); err == nil {
			t.Fatal("unsafe base accepted", base)
		}
	}
	const existing = `{"profile":"connected","accounts":{"gateway":{"mode":"custom","url":"https://host/v1","key":"test-key","models":["demo"],"file_sharing":{"demo":"selected"}}},"governance":{"rules":{"secret":"private"},"models":{"gateway":{"url":"https://host/v1","models":{"demo":{"secret":"deny"}}}}}}`
	if err := root.WriteFile(configName, []byte(existing), 0600); err != nil {
		t.Fatal(err)
	}
	if err := AddCustom(root, "second", "https://second.example/v1", []string{"demo"}, "custom", key); err != nil {
		t.Fatal(err)
	}
	c, err := load(root)
	if err != nil || c.Accounts["gateway"].FileSharing["demo"] != "selected" {
		t.Fatal("existing file sharing grant lost", err)
	}
	in := TextRequest{Account: "gateway", Model: "demo", Binding: strings.Repeat("a", 64), Prompt: "private"}
	if _, err := Infer(t.Context(), root, in); !errors.Is(err, ErrGovernanceBlocked) {
		t.Fatal("existing governance lost", err)
	}
	for _, profile := range []string{"restricted", "air-gapped", ""} {
		t.Setenv("TUKTUK_PROFILE", profile)
		if profile == "" {
			if err := root.WriteFile(configName, []byte(strings.Replace(existing, "connected", "local", 1)), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := AddCustom(root, "new", "https://host/v1", []string{"demo"}, "custom", key); err == nil {
			t.Fatal("enabled cloud access", profile)
		}
		if _, err := Infer(t.Context(), root, in); !errors.Is(err, ErrDisabled) {
			t.Fatal("allowed a custom request", profile, err)
		}
	}
}
