package engine_test

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
)

func TestAgentRedactsEachOutboundTurnWithoutRewritingHistory(t *testing.T) {
	root := fresh(t)
	var posts atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
			return
		}
		turn := int(posts.Add(1))
		data, err := io.ReadAll(req.Body)
		var wire struct {
			Input []struct {
				Content string `json:"content"`
			} `json:"input"`
			Tokens int `json:"max_output_tokens"`
		}
		if err != nil || json.Unmarshal(data, &wire) != nil || len(wire.Input) != 1 {
			t.Error("invalid provider body")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		text := wire.Input[0].Content
		if strings.Contains(text, agentGoal) || strings.Contains(text, "2+3") || strings.Count(text, "[REDACTED]") != turn {
			t.Errorf("incorrect provider redaction at turn %d: %s", turn, text)
		}
		if turn == 1 {
			if wire.Tokens != 4096 {
				t.Errorf("first reservation: %d", wire.Tokens)
			}
			agentResponse(t, w, `{"tool":"calculate","input":"2+3"}`)
		} else {
			if wire.Tokens != 128 {
				t.Errorf("last reservation: %d", wire.Tokens)
			}
			agentResponse(t, w, `{"final":"five"}`)
		}
	}))
	defer provider.Close()
	url := provider.URL + "/v1"
	cfg := fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":%q,"models":["demo"]}},"governance":{"rules":{"private":"^Find the sum[.]$|^2[+]3$"},"models":{"lab":{"url":%q,"models":{"demo":{"private":"redact"}}}}}}`, url, url)
	if err := home.Atomic(root, "models.json", []byte(cfg)); err != nil {
		t.Fatal(err)
	}
	e, v := startAgent(t, root, strings.Replace(boundedPlan, `"version":1`, `"version":1,"maxOutputTokens":4224`, 1))
	command := engine.ModelRequest{TaskID: v.ID, Seq: v.Task.Model.Seq, Binding: modelBinding(t, root), CommandID: "approve", MaxTurns: 2}
	result, err := e.Model(actor, v.ID, command)
	if err != nil || result.Status != "completed" || result.Task.Output == nil || *result.Task.Output != "five" || *result.OutputTokensRemaining != 0 {
		t.Fatal(result.Task, err)
	}
	prior, err := reopen(t, root).Model(actor, v.ID, command)
	if err != nil || prior.LastSeq != result.LastSeq || posts.Load() != 2 || *prior.OutputTokensRemaining != 0 {
		t.Fatal("replay changed output reservation or dispatched again", err)
	}
}
