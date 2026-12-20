package engine

import (
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"

	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

const AdvisorWorkflowID = "omt-advisor"

type AdvisorReviewRequest struct {
	CommandID string
	Account   string
	Model     string
	Prompt    string
}

// StartAdvisorReview pins one text-only model step. The workflow uses the
// standard model-authorization screen, never a conversation's auto-send path.
func (e *Engine) StartAdvisorReview(actor string, c AdvisorReviewRequest) (View, error) {
	if !liveAuthorization(policy.AuthenticatedOperator(actor), policy.RunStart, policy.StartTarget{Plan: AdvisorWorkflowID}).Permits(0) {
		return View{}, policy.ErrDenied
	}
	if !plan.ValidID(c.CommandID) || !plan.ValidID(c.Account) || !plan.ValidModelName(c.Model) ||
		len(c.Prompt) > plan.MaxModelPromptBytes || strings.TrimSpace(c.Prompt) == "" {
		return View{}, ErrInvalid
	}
	message, err := json.Marshal([]string{c.Prompt})
	if err != nil || len(message) > plan.MaxModelPromptBytes {
		return View{}, ErrInvalid
	}
	if !e.beginWork() {
		return View{}, ErrStopping
	}
	defer e.endWork()
	raw, err := json.Marshal(map[string]any{
		"version": 1, "id": AdvisorWorkflowID, "start": "review",
		"maxModelAttempts": 1, "maxOutputTokens": 1536,
		"steps": []map[string]any{
			{"id": "review", "type": "model", "chat": true, "account": c.Account, "model": c.Model, "prompt": string(message), "next": "done"},
			{"id": "done", "type": "end"},
		},
	}, json.Deterministic(true))
	if err != nil {
		return View{}, ErrInvalid
	}
	// Bind idempotency to the pinned workflow without duplicating the prompt in input.
	input := jsontext.Value(fmt.Sprintf(`{"advisor":"%x"}`, sha256.Sum256(raw)))
	hash, err := digest(AdvisorWorkflowID, input)
	if err != nil {
		return View{}, err
	}
	r, _, err := e.createRun(command{actor, c.CommandID}, AdvisorWorkflowID, hash, input, nil, raw)
	if err != nil {
		return View{}, err
	}
	return e.advance(r)
}
