package effect

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"

	"tuktuk/internal/plan"
)

// Gate is the operator's ordered policy for an action, also stored in the journal.
type Gate struct {
	Version   string `json:"version"`
	AllowEdit bool   `json:"allowEdit"`
	Hooks     []Hook `json:"hooks"`
}

type Hook struct {
	Type   string         `json:"type"`
	Field  string         `json:"field,omitempty"`
	Value  jsontext.Value `json:"value,omitzero"`
	Equals jsontext.Value `json:"equals,omitzero"`
}

// UnmarshalJSON enforces the same schema for current grants and replayed gates.
func (g *Gate) UnmarshalJSON(data []byte) error {
	var raw struct {
		Version   string `json:"version"`
		AllowEdit *bool  `json:"allowEdit"`
		Hooks     []Hook `json:"hooks"`
	}
	if len(data) > 64<<10 {
		return errors.New("effect gate exceeds 64 KiB")
	}
	if err := json.Unmarshal(data, &raw, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	if raw.AllowEdit == nil {
		return errors.New("effect gate requires a boolean allowEdit")
	}
	parsed := Gate{Version: raw.Version, AllowEdit: *raw.AllowEdit, Hooks: raw.Hooks}
	if !parsed.Valid() {
		return errors.New("invalid effect gate")
	}
	*g = parsed
	return nil
}

func (h *Hook) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type   string         `json:"type"`
		Field  jsontext.Value `json:"field"`
		Value  jsontext.Value `json:"value"`
		Equals jsontext.Value `json:"equals"`
	}
	if err := json.Unmarshal(data, &raw, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	parsed := Hook{Type: raw.Type, Value: raw.Value, Equals: raw.Equals}
	if raw.Field != nil {
		if raw.Field.Kind() != '"' || json.Unmarshal(raw.Field, &parsed.Field) != nil || !plan.ValidID(parsed.Field) {
			return errors.New("invalid effect hook field")
		}
		if parsed.Type == "review" {
			return errors.New("review hook does not take a field")
		}
	}
	if !parsed.valid() {
		return errors.New("invalid effect hook")
	}
	*h = parsed
	return nil
}

// Valid checks the intrinsic gate, without consulting the current grants.
func (g Gate) Valid() bool {
	if !plan.ValidID(g.Version) || len(g.Hooks) == 0 || len(g.Hooks) > 16 {
		return false
	}
	for i, h := range g.Hooks {
		if (h.Type == "review") != (i == len(g.Hooks)-1) || !h.valid() {
			return false
		}
	}
	return true
}

func (h Hook) valid() bool {
	switch h.Type {
	case "set":
		return plan.ValidID(h.Field) && scalar(h.Value) && h.Equals == nil
	case "denyIf":
		return plan.ValidID(h.Field) && h.Value == nil && scalar(h.Equals)
	case "review":
		return h.Field == "" && h.Value == nil && h.Equals == nil
	default:
		return false
	}
}

func scalar(v jsontext.Value) bool {
	switch v.Kind() {
	case '"', '0', 'n', 't', 'f':
		return v.IsValid()
	default:
		return false
	}
}

// ErrDenied means a valid body matched a denyIf hook.
var ErrDenied = errors.New("effect gate denied body")

// Apply starts from a replacement or original body and executes every hook in order.
func (g Gate) Apply(body jsontext.Value) (jsontext.Value, error) {
	if !g.Valid() {
		return nil, errors.New("invalid effect gate")
	}
	fields, err := plan.ParseInput(body)
	if err != nil {
		return nil, fmt.Errorf("invalid effect body: %w", err)
	}
	for _, h := range g.Hooks {
		switch h.Type {
		case "set":
			fields[h.Field] = h.Value
		case "denyIf":
			if v, ok := fields[h.Field]; ok && plan.EqualScalar(v, h.Equals) {
				return nil, fmt.Errorf("%w: field %q", ErrDenied, h.Field)
			}
		}
	}
	proposal, err := orderedJSON(fields)
	if err != nil {
		return nil, err
	}
	if len(proposal) > plan.MaxInput {
		return nil, errors.New("effect proposal exceeds 64 KiB")
	}
	return proposal, nil
}

// Digest binds the full policy, not just its version. Canonical ordering and
// string encoding remove syntax differences without rounding JSON numbers.
func (g Gate) Digest() string {
	if !g.Valid() {
		return ""
	}
	data, err := orderedJSON(g)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func orderedJSON(input any) (jsontext.Value, error) {
	data, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	value := jsontext.Value(data)
	if err := value.Format(jsontext.ReorderRawObjects(true)); err != nil {
		return nil, err
	}
	return value, nil
}
