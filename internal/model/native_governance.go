package model

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"

	"tuktuk/internal/pathsearch"
)

// Native turns keep role messages and call envelopes separate. Inspect the
// original fields before redaction, and never rewrite tool names, IDs or keys.
type nativePolicy struct {
	inspection inspectionPolicy
	rules      []classRule
	actions    classActions
}

func (p nativePolicy) classify(text string) (string, error) {
	if p.inspection.matches(text) {
		return "", ErrSensitiveInput
	}
	decision := classDecision(p.rules, p.actions, text)
	if decision == actionDeny {
		return "", ErrGovernanceBlocked
	}
	return decision, nil
}

func (p nativePolicy) final(text string) error {
	decision, err := p.classify(text)
	if err != nil {
		return err
	}
	if decision != actionAllow {
		return ErrGovernanceBlocked
	}
	return nil
}

func (p nativePolicy) active() bool { return len(p.inspection) != 0 || len(p.rules) != 0 }

func nativePolicyFor(g grant, model string) (nativePolicy, error) {
	p := nativePolicy{g.Inspection, g.governance.rules, g.governance.models[model]}
	if len(p.rules) != len(p.actions) {
		return nativePolicy{}, ErrGovernanceRequired
	}
	return p, p.final(model)
}

func prepareNative(input TextRequest, p nativePolicy) (*nativeTurn, error) {
	a := input.Agent
	n := &nativeTurn{history: make([]nativeObservation, 0, len(a.History))}
	if a.Turn < a.MaxTurns {
		n.tools = a.Tools
	}
	for _, o := range a.History {
		shared := sharedFind(o)
		for _, metadata := range [...]string{o.Tool, o.CallID} {
			if err := p.final(metadata); err != nil {
				return nil, err
			}
		}
		decision, err := p.classify(o.Input)
		if err != nil {
			return nil, err
		}
		var args []byte
		if o.Tool == findPathTool && !p.active() {
			args = []byte(o.Input) // Input is already validated canonical JSON.
		} else if o.Tool == findPathTool {
			q, ok := pathsearch.ParseQuery(o.Input)
			if !ok {
				return nil, errContractInput
			}
			if err := p.final(q.Kind); err != nil {
				return nil, err
			}
			nameDecision, err := p.classify(q.Name)
			if err != nil {
				return nil, err
			}
			if nameDecision == actionRedact {
				if shared {
					return nil, ErrGovernanceBlocked
				}
				q.Name = redactionMarker
			}
			if err := p.final(q.Name); err != nil {
				return nil, err
			}
			args, err = json.Marshal(q)
			if err != nil {
				return nil, errContractInput
			}
		} else {
			value := o.Input
			if decision == actionRedact {
				value = redactionMarker
			}
			if err := p.final(value); err != nil {
				return nil, err
			}
			args, err = json.Marshal(map[string]string{nativeTools[o.Tool].field: value})
			if err != nil {
				return nil, errContractInput
			}
		}
		if p.active() {
			if err := p.final(string(args)); err != nil {
				return nil, err
			}
			if err := inspectJSONStrings(jsontext.NewDecoder(bytes.NewReader(args)), p.final); err != nil {
				return nil, err
			}
		}
		result := o.Result
		if shared {
			err = p.checkSharedResult(result)
		} else {
			result, err = p.prepareResult(result)
		}
		if err != nil {
			return nil, err
		}
		n.history = append(n.history, nativeObservation{tool: o.Tool, id: o.CallID, result: result, args: args})
	}
	return n, nil
}

// A shared excerpt is an exact consented snapshot, not a redaction target.
// Inspect both the envelope and the raw source, including decoded JSON data.
func (p nativePolicy) checkSharedResult(result string) error {
	if !p.active() {
		return nil
	}
	if err := p.final(result); err != nil {
		return err
	}
	check := func(text string) error {
		prepared, err := p.prepareResult(text)
		if err == nil && prepared != text {
			return ErrGovernanceBlocked
		}
		return err
	}
	source := strings.TrimPrefix(result, pathsearch.SharedPrefix)
	if err := check(source); err != nil {
		return err
	}
	// Inspect both forms: the marker may be server-added or part of the file.
	if raw, truncated := strings.CutSuffix(source, pathsearch.SharedTruncatedSuffix); truncated {
		return check(raw)
	}
	return nil
}

func (p nativePolicy) prepareResult(result string) (string, error) {
	decision, err := p.classify(result)
	if err != nil {
		return "", err
	}
	if p.active() {
		// Tool results may themselves be JSON (e.g. text_stats). Inspect
		// decoded keys/values too, so an escaped field does not hide a match.
		data := jsontext.Value(result)
		if (data.Kind() == '{' || data.Kind() == '[') && data.IsValid(jsontext.AllowDuplicateNames(true)) {
			d := jsontext.NewDecoder(strings.NewReader(result), jsontext.AllowDuplicateNames(true))
			err = inspectJSONStrings(d, func(text string) error {
				class, err := p.classify(text)
				if class == actionRedact {
					decision = actionRedact
				}
				return err
			})
			if err != nil {
				return "", err
			}
		}
	}
	if decision == actionRedact {
		result = redactionMarker
	}
	return result, p.final(result)
}

func inspectJSONStrings(d *jsontext.Decoder, inspect func(string) error) error {
	for {
		token, err := d.ReadToken()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return errContractInput
		}
		if token.Kind() == '"' {
			if err := inspect(token.String()); err != nil {
				return err
			}
		}
	}
}

func inspectNativeWire(g grant, model string, body []byte) error {
	p, err := nativePolicyFor(g, model)
	if err != nil || !p.active() {
		return err
	}
	if err := p.final(string(body)); err != nil {
		return err
	}
	return inspectJSONStrings(jsontext.NewDecoder(bytes.NewReader(body)), p.final)
}
