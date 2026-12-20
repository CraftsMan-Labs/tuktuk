package engine

import (
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"

	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

// ChatRequest pins one transcript, not a caller-supplied workflow. A separate
// operator Model command must authorize the exact preview and account binding.
type ChatRequest struct {
	CommandID string `json:"commandId"`
	Account   string `json:"account"`
	Model     string `json:"model"`
	Prompt    string `json:"prompt"`
}

func (e *Engine) StartChat(actor string, c ChatRequest) (View, error) {
	const id = "chat"
	if !liveAuthorization(policy.AuthenticatedOperator(actor), policy.RunStart, policy.StartTarget{Plan: id}).Permits(0) {
		return View{}, policy.ErrDenied
	}
	if !plan.ValidID(c.CommandID) || !plan.ValidID(c.Account) || !plan.ValidModelName(c.Model) || plan.ChatMessages(c.Prompt) == nil {
		return View{}, ErrInvalid
	}
	if !e.beginWork() {
		return View{}, ErrStopping
	}
	defer e.endWork()
	raw, err := json.Marshal(map[string]any{
		"version": 1, "id": id, "start": "ask",
		"steps": []map[string]any{
			{"id": "ask", "type": "model", "chat": true, "account": c.Account, "model": c.Model, "prompt": c.Prompt, "next": "done"},
			{"id": "done", "type": "end"},
		},
	}, json.Deterministic(true))
	if err != nil {
		return View{}, ErrInvalid
	}
	// Include the exact plan in start idempotency without copying the transcript
	// into the workflow input. The existing replay digest stays unchanged.
	input := jsontext.Value(fmt.Sprintf(`{"chat":"%x"}`, sha256.Sum256(raw)))
	hash, err := digest(id, input)
	if err != nil {
		return View{}, err
	}
	r, _, err := e.createRun(command{actor, c.CommandID}, id, hash, input, nil, raw)
	if err != nil {
		return View{}, err
	}
	return e.advance(r)
}
