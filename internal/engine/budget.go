package engine

import "time"

const outputTokenReservation = 4096

func (r *run) deadline() time.Time {
	if r.plan.MaxExecutionSeconds == 0 {
		return time.Time{}
	}
	return r.Created.Add(time.Duration(r.plan.MaxExecutionSeconds) * time.Second)
}

func (r *run) tokensAfter(attempts int) int {
	tokens := r.plan.MaxOutputTokens
	if attempts > tokens/outputTokenReservation {
		return 0
	}
	return tokens - attempts*outputTokenReservation
}

func (r *run) remainingTokens() *int {
	if r.plan.MaxOutputTokens == 0 {
		return nil
	}
	left := r.tokensAfter(r.modelAttempts)
	return &left
}

// The intent already owns its reservation. Later sibling intents can commit
// before dispatch acquires a slot, so use this intent's ordinal, not the total.
func (r *run) outputTokenCap(ordinal int) int {
	if r.plan.MaxOutputTokens == 0 {
		return 0
	}
	return min(outputTokenReservation, r.tokensAfter(ordinal-1))
}

func (r *run) outputBudgetExhausted() bool {
	return r.plan.MaxOutputTokens != 0 && r.tokensAfter(r.modelAttempts) == 0
}

func (r *run) modelBudgetExhausted() bool {
	return r.modelAttempts >= r.plan.MaxModelAttempts || r.outputBudgetExhausted()
}

// Count committed intents, not successful calls. An interrupted request can be
// billable even if the process never received or persisted the response.
func (r *run) remainingAttempts() *int {
	if !r.plan.HasModels {
		return nil
	}
	left := max(0, r.plan.MaxModelAttempts-r.modelAttempts)
	if r.plan.MaxOutputTokens != 0 {
		tokens := r.tokensAfter(r.modelAttempts)
		attempts := tokens / outputTokenReservation
		if tokens%outputTokenReservation != 0 {
			attempts++
		}
		left = min(left, attempts)
	}
	return &left
}

// Check under the run lock, including a second operator command that races
// the drain. Refusing a revision leaves the existing draft available to review.
func (r *run) overBudget(kind string) bool {
	return r.modelBudgetExhausted() && needsModelBudget(kind)
}

func needsModelBudget(kind string) bool {
	return kind == "model.intent" || kind == "agent.intent" || kind == "agent.revised" ||
		kind == "agent.approved" || kind == "agent.find_decided"
}

func (r *run) overExplicitBudget(kind string) bool {
	return (r.plan.ExplicitBudget || r.plan.MaxOutputTokens != 0) && r.overBudget(kind)
}

func (r *run) attemptsExhausted(t *task) bool {
	if !r.modelBudgetExhausted() {
		return false
	}
	switch t.Phase {
	case "execute":
		kind := r.plan.Steps[t.StepID].Type
		return (kind == "agent" || kind == "model") && !t.Blocked()
	case "model", "agent", "workspace", "find":
		return !t.Blocked()
	}
	// Do not discard a final draft or interrupt an unresolved request.
	return false
}

func (r *run) modelBudgetError() string {
	if r.modelAttempts >= r.plan.MaxModelAttempts {
		return "Run model attempt limit reached."
	}
	return "Run output token limit reached."
}

func (r *run) budgetFailure(t *task) change {
	c := t.finish("failed", "failed")
	c.Error = r.modelBudgetError()
	return c
}
