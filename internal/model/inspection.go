package model

import (
	"encoding/json/v2"
	"regexp"
	"slices"
)

const (
	maxPIIPatterns  = 32
	maxPatternBytes = 512
)

type inspectionPolicy []*regexp.Regexp

func (p *inspectionPolicy) UnmarshalJSON(raw []byte) error {
	var rules []string
	if err := json.Unmarshal(raw, &rules); err != nil || len(rules) == 0 || len(rules) > maxPIIPatterns {
		return ErrConfig
	}
	compiled := make(inspectionPolicy, len(rules))
	for i, rule := range rules {
		if rule == "" || len(rule) > maxPatternBytes {
			return ErrConfig
		}
		pattern, err := regexp.Compile(rule)
		if err != nil {
			return ErrConfig
		}
		compiled[i] = pattern
	}
	*p = compiled
	return nil
}

func (p inspectionPolicy) matches(text string) bool {
	for _, pattern := range p {
		if pattern.MatchString(text) {
			return true
		}
	}
	return false
}

func (p inspectionPolicy) same(other inspectionPolicy) bool {
	return slices.EqualFunc(p, other, func(a, b *regexp.Regexp) bool { return a.String() == b.String() })
}
