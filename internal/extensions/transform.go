package extensions

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
)

const (
	maxTransformSteps = 16
	maxTransformText  = 4096
	maxLiteral        = 256
)

type instruction struct {
	Op      string         `json:"op"`
	Operand jsontext.Value `json:"text"`
	literal string
}

func validateTransform(text string, program []instruction) error {
	if len(program) == 0 || len(program) > maxTransformSteps {
		return errors.New("expected 1 to 16 inspector transform steps")
	}
	// Trimming can only shrink the text. Budget every affix without relying
	// on trimming, so validation never has to execute an ungranted program.
	size := len(text)
	for i := range program {
		step := &program[i]
		switch step.Op {
		case "trim":
			if step.Operand != nil {
				return errors.New("trim does not accept an operand")
			}
		case "prefix", "suffix":
			if step.Operand.Kind() != '"' || json.Unmarshal(step.Operand, &step.literal) != nil || len(step.literal) > maxLiteral {
				return errors.New("invalid inspector transform literal")
			}
			size += len(step.literal)
		default:
			return errors.New("unsupported inspector transform instruction")
		}
	}
	if size > maxTransformText {
		return errors.New("inspector transform exceeds text budget")
	}
	return nil
}

// runTransform takes only bounded, validated package text and instructions.
// The only result is text; no host state or services are passed in.
func runTransform(text string, program []instruction) string {
	for _, step := range program {
		switch step.Op {
		case "trim":
			text = strings.TrimSpace(text)
		case "prefix":
			text = step.literal + text
		case "suffix":
			text += step.literal
		}
	}
	return text
}
