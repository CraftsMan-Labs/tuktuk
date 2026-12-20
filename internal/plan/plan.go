// Package plan validates the complete graph before any run can be created.
package plan

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
	"time"

	"tuktuk/internal/agent"
	"tuktuk/internal/home"
)

const MaxPlan = 256 << 10
const MaxInput = 64 << 10
const MaxModelPromptBytes = 16 << 10
const MaxModelAttempts = 512
const maxExecutionSeconds = (1<<63 - 1) / int64(time.Second)

type Input map[string]jsontext.Value

type Plan struct {
	AgentProtocol       agent.Protocol
	MaxModelAttempts    int
	MaxOutputTokens     int
	MaxExecutionSeconds int
	HasModels           bool
	ExplicitBudget      bool
	ID                  string
	Start               string
	Steps               map[string]Step
	Owners              map[string]string // Step ID to child entry ID; the root owner is "".
}

type Step struct {
	ID          string         `json:"id"`
	Type        string         `json:"type"`
	Field       string         `json:"field"`
	Equals      jsontext.Value `json:"equals"`
	OnTrue      string         `json:"onTrue"`
	OnFalse     string         `json:"onFalse"`
	Prompt      string         `json:"prompt"`
	Chat        bool           `json:"chat,omitzero"`
	Account     string         `json:"account"`
	Model       string         `json:"model"`
	Tools       []string       `json:"tools"`
	MaxTurns    int            `json:"maxTurns"`
	ReviewFinal bool           `json:"reviewFinal,omitzero"`
	OnApprove   string         `json:"onApprove"`
	Signal      string         `json:"signal"`
	Key         string         `json:"key"`
	Until       *time.Time     `json:"until"`
	OnSignal    string         `json:"onSignal"`
	OnTimeout   string         `json:"onTimeout"`
	Action      string         `json:"action"`
	Body        jsontext.Value `json:"body"`
	Children    []string       `json:"children"`
	Join        string         `json:"join"`
	NextStep    string         `json:"next"`
}

// successors are the edges that stay within the current task.
func (s Step) successors() [6]string {
	return [6]string{s.OnTrue, s.OnFalse, s.OnApprove, s.OnSignal, s.OnTimeout, s.NextStep}
}

// SignalFrom follows only same-owner edges available from the committed checkpoint.
func (p *Plan) SignalFrom(step, name, key string) (Step, bool) {
	owner, ok := p.Owners[step]
	if !ok {
		return Step{}, false
	}
	seen := make(map[string]bool)
	var find func(string) (Step, bool)
	find = func(id string) (Step, bool) {
		if id == "" || seen[id] || p.Owners[id] != owner {
			return Step{}, false
		}
		seen[id] = true
		s := p.Steps[id]
		if s.Type == "signal" && s.Signal == name && s.Key == key {
			return s, true
		}
		for _, next := range s.successors() {
			if target, ok := find(next); ok {
				return target, true
			}
		}
		return Step{}, false
	}
	return find(step)
}

func ParseInput(data []byte) (Input, error) {
	var in Input
	if len(data) > MaxInput || json.Unmarshal(data, &in) != nil || in == nil {
		return nil, errors.New("input must be a JSON object of at most 64 KiB")
	}
	return in, nil
}

func Load(root *os.Root, id string) (jsontext.Value, error) {
	if !ValidID(id) {
		return nil, errors.New("invalid workflow ID")
	}
	data, err := home.Read(root, "workflows/"+id+".json", MaxPlan)
	if err != nil {
		return nil, err
	}
	p, err := Parse(data)
	if err != nil {
		return nil, err
	}
	if p.ID != id {
		return nil, errors.New("workflow ID does not match file name")
	}
	return data, nil
}

func Parse(data []byte) (*Plan, error) {
	return ParseWithProtocol(data, agent.CurrentProtocol)
}

// ParseWithProtocol validates a pinned plan with its original prompt formatter.
func ParseWithProtocol(data []byte, protocol agent.Protocol) (*Plan, error) {
	if protocol < agent.LegacyProtocol || protocol > agent.CurrentProtocol {
		return nil, errors.New("unsupported agent prompt protocol")
	}
	var doc struct {
		Version             int              `json:"version"`
		ID                  string           `json:"id"`
		Start               string           `json:"start"`
		MaxModelAttempts    jsontext.Value   `json:"maxModelAttempts"`
		MaxOutputTokens     jsontext.Value   `json:"maxOutputTokens"`
		MaxExecutionSeconds jsontext.Value   `json:"maxExecutionSeconds"`
		Steps               []jsontext.Value `json:"steps"`
	}
	if len(data) > MaxPlan {
		return nil, errors.New("workflow exceeds 256 KiB")
	}
	if err := json.Unmarshal(data, &doc, json.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	if doc.Version != 1 || !ValidID(doc.ID) || !ValidID(doc.Start) || len(doc.Steps) == 0 || len(doc.Steps) > 64 {
		return nil, errors.New("expected a version 1 workflow with valid IDs and 1–64 steps")
	}
	attempts := MaxModelAttempts
	if doc.MaxModelAttempts != nil && (json.Unmarshal(doc.MaxModelAttempts, &attempts) != nil || attempts < 1 || attempts > MaxModelAttempts) {
		return nil, fmt.Errorf("maxModelAttempts must be between 1 and %d", MaxModelAttempts)
	}
	var tokens, seconds int
	if doc.MaxOutputTokens != nil && (json.Unmarshal(doc.MaxOutputTokens, &tokens) != nil || tokens < 1) {
		return nil, errors.New("maxOutputTokens must be a positive integer")
	}
	if doc.MaxExecutionSeconds != nil && (json.Unmarshal(doc.MaxExecutionSeconds, &seconds) != nil ||
		seconds < 1 || int64(seconds) > maxExecutionSeconds) {
		return nil, fmt.Errorf("maxExecutionSeconds must be between 1 and %d", maxExecutionSeconds)
	}
	p := &Plan{
		AgentProtocol:       protocol,
		MaxModelAttempts:    attempts,
		MaxOutputTokens:     tokens,
		MaxExecutionSeconds: seconds,
		ExplicitBudget:      doc.MaxModelAttempts != nil,
		ID:                  doc.ID, Start: doc.Start,
		Steps:  make(map[string]Step, len(doc.Steps)),
		Owners: make(map[string]string, len(doc.Steps)),
	}
	signals := make(map[[2]string]bool)
	for _, raw := range doc.Steps {
		var s Step
		if err := json.Unmarshal(raw, &s, json.RejectUnknownMembers(true)); err != nil {
			return nil, err
		}
		if !ValidID(s.ID) || p.Steps[s.ID].ID != "" {
			return nil, errors.New("invalid or duplicate step ID")
		}
		// Count members as well: even a null or empty field from another variant is invalid.
		var members map[string]jsontext.Value
		if err := json.Unmarshal(raw, &members); err != nil {
			return nil, err
		}
		valid := false
		switch s.Type {
		case "branch":
			valid = len(members) == 6 && s.Field != "" && ValidID(s.OnTrue) && ValidID(s.OnFalse) && s.Equals != nil && s.Equals.Kind() != '{' && s.Equals.Kind() != '['
		case "approval":
			valid = len(members) == 4 && strings.TrimSpace(s.Prompt) != "" && ValidID(s.OnApprove)
		case "effect":
			valid = len(members) == 5 && ValidID(s.Action) && ValidID(s.NextStep) &&
				s.Body.Kind() == '{' && len(s.Body) <= MaxInput
			// Send the same bytes before and after the journal encodes the pinned plan.
			if valid {
				valid = s.Body.Format(jsontext.ReorderRawObjects(true)) == nil && len(s.Body) <= MaxInput
			}
		case "model":
			p.HasModels = true
			valid = (len(members) == 6 || len(members) == 7 && s.Chat) && ValidID(s.Account) && ValidModelName(s.Model) &&
				len(s.Prompt) <= MaxModelPromptBytes && strings.TrimSpace(s.Prompt) != "" && ValidID(s.NextStep)
			if valid && s.Chat {
				valid = ChatMessages(s.Prompt) != nil
			}
		case "agent":
			p.HasModels = true
			validReview := len(members) == 8 && members["reviewFinal"] == nil || len(members) == 9 && s.ReviewFinal
			valid = validReview && ValidID(s.Account) && ValidModelName(s.Model) &&
				len(s.Prompt) <= agent.MaxGoalBytes && strings.TrimSpace(s.Prompt) != "" &&
				agent.ValidTools(s.Tools) && s.MaxTurns >= agent.MinTurns && s.MaxTurns <= agent.MaxTurns &&
				ValidID(s.NextStep) && len(protocol.TurnPrompt(s.Prompt, s.Tools, nil, 1, s.MaxTurns)) <= agent.MaxPromptBytes
			if s.Chat {
				valid = len(members) == 9 && members["reviewFinal"] == nil &&
					ValidID(s.Account) && ValidModelName(s.Model) && ValidID(s.NextStep) &&
					ChatMessages(s.Prompt) != nil && agent.ValidNativeTools(s.Tools) &&
					s.MaxTurns >= agent.MinTurns && s.MaxTurns <= agent.MaxTurns
			}
		case "signal":
			pair := [2]string{s.Signal, s.Key}
			valid = ValidID(s.Signal) && ValidID(s.Key) && ValidID(s.OnSignal) && !signals[pair]
			signals[pair] = true
			if s.Until == nil {
				valid = valid && len(members) == 5
			} else {
				raw := string(members["until"])
				valid = valid && len(members) == 7 && ValidID(s.OnTimeout) && strings.HasSuffix(raw, `Z"`) && len(raw) <= len(`"2006-01-02T15:04:05.000000000Z"`) && !strings.Contains(raw, ",")
			}
		case "parallel":
			valid = len(members) == 5 && len(s.Children) >= 2 && len(s.Children) <= 16 &&
				ValidID(s.NextStep) && (s.Join == "allSettled" || s.Join == "failFast" || s.Join == "any")
		case "end":
			valid = len(members) == 2
		}
		if !valid {
			return nil, fmt.Errorf("invalid step %q", s.ID)
		}
		p.Steps[s.ID] = s
	}
	// In a finite acyclic graph with valid successors only an end can be a leaf.
	visited := make(map[string]bool, len(p.Steps))
	var visit func(string, string) error
	visit = func(id, owner string) error {
		if done, seen := visited[id]; seen {
			if p.Owners[id] != owner {
				return fmt.Errorf("edge crosses task scope at %q", id)
			}
			if !done {
				return fmt.Errorf("cycle at %q", id)
			}
			return nil
		}
		s, ok := p.Steps[id]
		if !ok {
			return fmt.Errorf("missing step %q", id)
		}
		visited[id] = false
		p.Owners[id] = owner
		for _, next := range s.successors() {
			if next != "" {
				if err := visit(next, owner); err != nil {
					return err
				}
			}
		}
		for _, child := range s.Children {
			if len(child) > 62 || !ValidID(child) {
				return fmt.Errorf("invalid child entry %q", child)
			}
			if _, seen := visited[child]; seen {
				return fmt.Errorf("child entry %q is already reachable", child)
			}
			if err := visit(child, child); err != nil {
				return err
			}
		}
		visited[id] = true
		return nil
	}
	if err := visit(doc.Start, ""); err != nil {
		return nil, err
	}
	if len(visited) != len(p.Steps) {
		return nil, errors.New("unreachable step")
	}
	return p, nil
}

func (s Step) Next(input Input) (string, error) {
	value, ok := input[s.Field]
	if !ok {
		return "", fmt.Errorf("missing input field %q", s.Field)
	}
	if EqualScalar(value, s.Equals) {
		return s.OnTrue, nil
	}
	return s.OnFalse, nil
}

// EqualScalar compares a valid JSON value to a scalar without rounding numbers.
func EqualScalar(a, b jsontext.Value) bool {
	a, b = bytes.TrimSpace(a), bytes.TrimSpace(b)
	if a.Kind() != b.Kind() {
		return false
	}
	if bytes.Equal(a, b) {
		return true
	}
	switch a.Kind() {
	case '"':
		var x, y string
		return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && x == y
	case '0':
		x, e := decimal(string(a))
		y, f := decimal(string(b))
		return x == y && e.Cmp(f) == 0
	default:
		return false
	}
}

// Compare exact decimal values without float rounding or expanding huge exponents.
func decimal(n string) (string, *big.Int) {
	exponent := new(big.Int)
	if i := strings.IndexAny(n, "eE"); i >= 0 {
		exponent.SetString(n[i+1:], 10)
		n = n[:i]
	}
	sign := ""
	if n[0] == '-' {
		sign = "-"
		n = n[1:]
	}
	whole, frac, _ := strings.Cut(n, ".")
	digits := strings.TrimLeft(whole+frac, "0")
	if digits == "" {
		return "", new(big.Int)
	}
	coeff := strings.TrimRight(digits, "0")
	return sign + coeff, exponent.Add(exponent, big.NewInt(int64(len(digits)-len(coeff)-len(frac))))
}

// ChatMessages decodes a bounded conversation. Positions, never caller-supplied
// role names, identify the user and assistant.
func ChatMessages(prompt string) []string {
	var messages []string
	if len(prompt) > MaxModelPromptBytes || json.Unmarshal([]byte(prompt), &messages) != nil || len(messages)%2 != 1 {
		return nil
	}
	for _, text := range messages {
		if strings.TrimSpace(text) == "" {
			return nil
		}
	}
	return messages
}
