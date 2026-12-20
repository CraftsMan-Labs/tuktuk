package model

import (
	"encoding/json/v2"
	"errors"
	"math"
	"net/http"
	"strings"
	"testing"
)

func TestUsageProviderTelemetry(t *testing.T) {
	const pricing = `{"usd_per_million":{"metered":{"input":2,"output":5,"cache_read":1,"cache_write":4}}}`
	const responseDelta = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"answer\"}\n\n"
	const responseUsage = `{"input_tokens":100,"output_tokens":20,"input_tokens_details":{"cached_tokens":20,"cache_write_tokens":10}}`
	const incompleteResponse = "data: {\"type\":\"response.incomplete\",\"response\":{\"usage\":" + responseUsage + "}}\n\n"
	const anthropicStart = `data: {"type":"message_start","message":{"role":"assistant","content":[],"usage":{"input_tokens":100,"output_tokens":2,"cache_read_input_tokens":20,"cache_creation_input_tokens":10}}}` + "\n\n"
	const anthropicBlocks = `data: {"type":"content_block_start","content_block":{"type":"text","text":"answer"}}

data: {"type":"content_block_stop"}

`
	for _, tc := range []struct {
		name, mode, body       string
		stream, unpriced, fail bool
		in, out, read, write   uint64
		unknown                [4]uint64
		estimate, reported     float64
	}{
		{
			name: "Completions non-stream provider charge", mode: "custom",
			body: `{"choices":[{"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":20,"cache_write_tokens":10},"cost":0.005}}`,
			in:   100, out: 20, read: 20, write: 10, reported: 0.005,
		},
		{
			name: "Completions stream usage chunk", mode: "custom", stream: true,
			body: completionDelta + completionStop + `data: {"choices":[],"usage":{"prompt_tokens":200,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":10,"cache_write_tokens":0}}}` + "\n\n" + completionDone,
			in:   200, out: 20, read: 10, estimate: 0.00049,
		},
		{
			name: "Responses non-stream without cache write or USD charge", mode: "api", unpriced: true,
			body: `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}],"usage":{"input_tokens":100,"output_tokens":20,"input_tokens_details":{"cached_tokens":0},"cost":2,"currency":"EUR"}}`,
			in:   100, out: 20, unknown: [4]uint64{0, 0, 0, 1},
		},
		{
			name: "Responses streaming terminal", mode: "custom-responses", stream: true,
			body: responseDelta + `data: {"type":"response.completed","response":{"usage":` + responseUsage + "}}\n\n",
			in:   100, out: 20, read: 20, write: 10, estimate: 0.0003,
		},
		{
			name: "ChatGPT streaming incomplete still reports usage", mode: "chatgpt", stream: true, fail: true,
			body: responseDelta + incompleteResponse,
			in:   100, out: 20, read: 20, write: 10, estimate: 0.0003,
		},
		{
			name: "Anthropic non-stream counts cache in total input", mode: "anthropic",
			body: strings.Replace(anthropicReply, `"output_tokens":5`, `"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":20,"cache_creation_input_tokens":10`, 1),
			in:   130, out: 20, read: 20, write: 10, estimate: 0.00036,
		},
		{
			name: "Anthropic stream cumulative counts are not summed", mode: "anthropic", stream: true,
			body: anthropicStart + anthropicBlocks + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":20,"cache_read_input_tokens":30}}` + "\n\n" + `data: {"type":"message_stop"}` + "\n\n",
			in:   140, out: 20, read: 30, write: 10, estimate: 0.00037,
		},
		{
			name: "Interrupted Anthropic stream input but no final output", mode: "anthropic", stream: true, unpriced: true, fail: true,
			body: anthropicStart + anthropicBlocks,
			in:   130, read: 20, write: 10, unknown: [4]uint64{0, 1, 0, 0},
		},
		{
			name: "Malformed measurement is not a reported zero", mode: "custom", unpriced: true,
			body:  `{"choices":[{"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":-100,"completion_tokens":0,"prompt_tokens_details":{"cached_tokens":"missing","cache_write_tokens":4}}}`,
			write: 4, unknown: [4]uint64{1, 0, 1, 0},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := testRoot(t)
			if err := root.WriteFile(usagePricingFile, []byte(pricing), 0600); err != nil {
				t.Fatal(err)
			}
			SetUsageEnabled(root, true)
			t.Cleanup(func() { SetUsageEnabled(root, false) })
			s := service{transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if tc.mode == "custom" || tc.mode == "anthropic" {
					var body completionRequest
					if err := json.UnmarshalRead(req.Body, &body); err != nil {
						t.Fatal(err)
					}
					if (body.StreamOptions != nil && body.StreamOptions.IncludeUsage) != (tc.mode == "custom" && tc.stream) {
						t.Fatal("wrong request for provider usage stream")
					}
				}
				res, err := wireResponse(http.StatusOK, tc.body)
				if tc.stream && tc.mode != "chatgpt" {
					res.Header = http.Header{"Content-Type": {"text/event-stream"}}
				}
				return res, err
			})}
			out, err := s.respond(t.Context(), root, "selected", grant{Mode: tc.mode, URL: "https://provider.example"}, "synthetic-private-key", turnRequest{Stream: tc.stream, Model: "metered"}, 50, func() error { return nil }, nil)
			if tc.fail && (out != (TextOutput{}) || !errors.Is(err, ErrUncertain)) || !tc.fail && (out.Text == "" || out.Call != nil || err != nil) {
				t.Fatalf("response output %+v, error %v", out, err)
			}
			snap, _ := ReadUsage(root)
			m := snap.Total
			if m.Attempts != 1 || len(snap.Rows) != 1 || snap.Rows[0].UsageTotals != m || snap.Rows[0].Model != "metered" || snap.Rows[0].Account != "selected" {
				t.Fatalf("incorrect attribution: %+v", snap)
			}
			for i, metric := range [...]UsageMetric{m.Input, m.Output, m.CacheRead, m.CacheWrite} {
				want := [...]uint64{tc.in, tc.out, tc.read, tc.write}[i]
				if metric.Tokens != want || metric.Unknown != tc.unknown[i] {
					t.Errorf("metric %d: got %+v, want %d tokens with %d unknown", i, metric, want, tc.unknown[i])
				}
			}
			if math.Abs(m.ReportedUSD-tc.reported) > 1e-12 || math.Abs(m.EstimatedUSD-tc.estimate) > 1e-12 ||
				(m.Reported == 1) != (tc.reported != 0) || (m.Estimated == 1) != (tc.estimate != 0) || (m.Unpriced == 1) != tc.unpriced {
				t.Errorf("incorrect cost: %+v", m)
			}
		})
	}
}

func TestUsageWindowIsolationAndLateResponse(t *testing.T) {
	a, b := testRoot(t), testRoot(t)
	t.Cleanup(func() { SetUsageEnabled(a, false); SetUsageEnabled(b, false) })
	const usage = `data: {"choices":[],"usage":{"prompt_tokens":20,"completion_tokens":1,"cost":0}}` + "\n\n"
	const config = `{"chat_completions_include_usage":false}`
	if err := b.WriteFile(usagePricingFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	SetUsageEnabled(b, true)
	var restart, expectUsageOption bool
	s := service{transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body completionRequest
		if err := json.UnmarshalRead(req.Body, &body); err != nil || (body.StreamOptions != nil) != expectUsageOption {
			t.Fatalf("unexpected stream options: %+v (%v)", body.StreamOptions, err)
		}
		if restart {
			SetUsageEnabled(a, false)
			SetUsageEnabled(a, true)
		}
		res, err := wireResponse(http.StatusOK, completionDelta+completionStop+usage+completionDone)
		res.Header = http.Header{"Content-Type": {"text/event-stream"}}
		return res, err
	})}
	call := func(rootA bool) {
		root := b
		if rootA {
			root = a
		}
		if _, err := s.respond(t.Context(), root, "account", grant{Mode: "custom", URL: "https://provider.example"}, "key", turnRequest{Stream: true, Model: "demo"}, 0, func() error { return nil }, nil); err != nil {
			t.Fatal(err)
		}
	}
	call(true) // Inference while disabled must not be counted anywhere.
	call(false)
	if _, ok := ReadUsage(a); ok {
		t.Fatal("disabled service returned usage")
	}
	SetUsageEnabled(a, true)
	expectUsageOption, restart = true, true
	call(true)
	if got, ok := ReadUsage(a); !ok || got.Total.Attempts != 0 {
		t.Fatalf("new window counted a late response: %+v", got.Total)
	}
	restart = false
	call(true)
	call(true)
	for _, tc := range []struct {
		isA  bool
		want uint64
	}{{true, 2}, {false, 1}} {
		root := b
		if tc.isA {
			root = a
		}
		got, ok := ReadUsage(root)
		if !ok || got.Total.Attempts != tc.want || got.Total.Reported != tc.want || got.Total.Input.Tokens != 20*tc.want || got.Total.Unpriced != 0 {
			t.Fatalf("usage lost, crossed service boundaries, or treated zero cost as missing: %+v", got.Total)
		}
	}
}
