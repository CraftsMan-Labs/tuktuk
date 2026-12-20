package model

import (
	"encoding/json/jsontext"
	"slices"
	"strconv"
	"strings"

	"tuktuk/internal/agent"
	"tuktuk/internal/plan"
	"tuktuk/internal/workspace"
)

const redactionMarker = "[REDACTED]"

func classDecision(rules []classRule, actions classActions, text string) string {
	decision := actionAllow
	for _, rule := range rules {
		action := actions[rule.name]
		if action == actionAllow || !rule.pattern.MatchString(text) {
			continue
		}
		if action != actionRedact {
			return actionDeny
		}
		decision = actionRedact
	}
	return decision
}

func (g modelGovernance) prepare(input TextRequest, legacy inspectionPolicy) (string, error) {
	if len(g.rules) == 0 {
		return input.Prompt, nil
	}
	actions := g.models[input.Model]
	if len(actions) != len(g.rules) {
		return "", ErrGovernanceRequired
	}
	decide := func(text string) string { return classDecision(g.rules, actions, text) }
	original := input.Prompt
	if decide(input.Model) != actionAllow || decide(original) == actionDeny {
		return "", ErrGovernanceBlocked
	}
	// Inspect original decoded agent data before performing any redaction.
	var fields []agentDataField
	if input.Agent != nil {
		var err error
		fields, err = agentDataFields(original, input.Agent, decide)
		if err != nil {
			return "", err
		}
	}
	var spans []textSpan
	for _, rule := range g.rules {
		if actions[rule.name] == actionRedact && rule.pattern.MatchString(original) {
			spans = append(spans, overlappingSpans(rule.program, original)...)
		}
	}
	slices.SortFunc(spans, func(a, b textSpan) int { return a.start - b.start })
	if input.Agent != nil {
		// An assembled-prompt match may remove a data field, but may never
		// remove its delimiters, another field or the protocol instructions.
		for i, at := 0, 0; i < len(spans); i++ {
			for at < len(fields) && fields[at].span.end <= spans[i].start {
				at++
			}
			if at == len(fields) || spans[i].start < fields[at].span.start || spans[i].end > fields[at].span.end {
				return "", ErrGovernanceBlocked
			}
			fields[at].redact = true
		}
		spans = spans[:0]
		for _, field := range fields {
			if field.redact {
				spans = append(spans, field.span)
			}
		}
		// For each changed decoded field, the value is now exactly the marker.
		if len(spans) != 0 {
			if legacy.matches(redactionMarker) {
				return "", ErrSensitiveInput
			}
			if decide(redactionMarker) != actionAllow {
				return "", ErrGovernanceBlocked
			}
		}
	} else {
		merged := spans[:0]
		for _, span := range spans {
			merged = mergeSpan(merged, span)
		}
		spans = merged
	}
	if len(spans) == 0 {
		return original, nil
	}
	size := len(original)
	for _, span := range spans {
		size += len(redactionMarker) - (span.end - span.start)
	}
	if size > plan.MaxModelPromptBytes {
		return "", ErrGovernanceBlocked
	}
	var redacted strings.Builder
	redacted.Grow(size)
	var end int
	for _, span := range spans {
		redacted.WriteString(original[end:span.start])
		redacted.WriteString(redactionMarker)
		end = span.end
	}
	redacted.WriteString(original[end:])
	prompt := redacted.String()
	if legacy.matches(prompt) {
		return "", ErrSensitiveInput
	}
	if decide(prompt) != actionAllow {
		return "", ErrGovernanceBlocked
	}
	return prompt, nil
}

type agentDataField struct {
	span   textSpan
	redact bool
}

// The pinned protocol writes its compact JSON data on the last line. Match
// the complete original first, then use the decoder's byte offsets to replace
// entire data fields without touching JSON syntax or instructions.
func agentDataFields(prompt string, a *AgentContext, decide func(string) string) ([]agentDataField, error) {
	if (a.Protocol != agent.LegacyProtocol && a.Protocol != agent.CurrentProtocol) ||
		a.Turn < 1 || a.Turn > a.MaxTurns || a.MaxTurns < agent.MinTurns || a.MaxTurns > agent.MaxTurns ||
		prompt != a.Protocol.TurnPrompt(a.Goal, a.Tools, a.History, a.Turn, a.MaxTurns) {
		return nil, errContractInput
	}
	start := strings.LastIndexByte(prompt, '\n') + 1
	data := prompt[start:]
	d := jsontext.NewDecoder(strings.NewReader(data))
	var fields []agentDataField
	for d.PeekKind() != 0 {
		before := int(d.InputOffset())
		kind, count := d.StackIndex(d.StackDepth())
		token, err := d.ReadToken()
		if err != nil {
			return nil, errContractInput
		}
		if token.Kind() != '"' {
			continue
		}
		decision := decide(token.String())
		if decision == actionDeny {
			return nil, ErrGovernanceBlocked
		}
		mutable := false
		if kind == '{' && count%2 == 1 { // Object value, not key.
			pointer := string(d.StackPointer())
			mutable = pointer == "/goal"
			if obs, ok := strings.CutPrefix(pointer, "/observations/"); ok {
				index, name, _ := strings.Cut(obs, "/")
				mutable = name == "input" || name == "result" || name == "feedback"
				if i, err := strconv.Atoi(index); err == nil && i < len(a.History) && name == "input" && a.History[i].Tool == "edit_file" {
					path, old, replacement, ok := workspace.EditFields(token.String())
					if !ok {
						return nil, errContractInput
					}
					for _, value := range [...]string{path, old, replacement} {
						switch decide(value) {
						case actionDeny:
							return nil, ErrGovernanceBlocked
						case actionRedact:
							decision = actionRedact
						}
					}
				}
			}
		}
		if mutable {
			quote := before + strings.IndexByte(data[before:int(d.InputOffset())], '"')
			fields = append(fields, agentDataField{textSpan{start + quote + 1, start + int(d.InputOffset()) - 1}, decision == actionRedact})
		} else if decision == actionRedact {
			return nil, ErrGovernanceBlocked
		}
	}
	return fields, nil
}
