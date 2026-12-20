package model

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"maps"
	"os"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"

	"tuktuk/internal/effect"
	"tuktuk/internal/plan"
)

const (
	maxClassRules   = 32
	maxClassProgram = 512
	actionAllow     = "allow"
	actionDeny      = "deny"
	actionRedact    = "redact"
)

var (
	ErrGovernanceRequired = errors.New("model destination requires an explicit data policy")
	ErrGovernanceBlocked  = errors.New("outbound data was blocked by data policy")
)

type classRule struct {
	name    string
	pattern *regexp.Regexp
	program *syntax.Prog
}

type modelDestination struct {
	URL    string                  `json:"url"`
	Models map[string]classActions `json:"models"`
}

type classActions map[string]string

type governanceConfig struct {
	rules   []classRule
	models  map[string]modelDestination        // exact endpoint and models by account
	effects map[string]map[string]classActions // action, URL, class
}

func (g *governanceConfig) UnmarshalJSON(raw []byte) error {
	var wire struct {
		Rules   map[string]string                  `json:"rules"`
		Models  map[string]modelDestination        `json:"models"`
		Effects map[string]map[string]classActions `json:"effects"`
	}
	if json.Unmarshal(raw, &wire, json.RejectUnknownMembers(true)) != nil || len(wire.Rules) == 0 || len(wire.Rules) > maxClassRules {
		return ErrConfig
	}
	rules := make([]classRule, 0, len(wire.Rules))
	for name, source := range wire.Rules {
		if !plan.ValidID(name) || len(source) == 0 || len(source) > maxPatternBytes {
			return ErrConfig
		}
		parsed, err := syntax.Parse(source, syntax.Perl)
		if err != nil || !boundedRule(parsed, maxClassProgram) {
			return ErrConfig
		}
		program, err := syntax.Compile(parsed.Simplify())
		if err != nil || len(program.Inst) > maxClassProgram || emptyRule(program) {
			return ErrConfig
		}
		pattern, err := regexp.Compile(source)
		if err != nil {
			return ErrConfig
		}
		rules = append(rules, classRule{name, pattern, program})
	}
	slices.SortFunc(rules, func(a, b classRule) int { return strings.Compare(a.name, b.name) })
	validActions := func(actions classActions, model bool) bool {
		if actions == nil {
			return false
		}
		for name, action := range actions {
			if _, ok := wire.Rules[name]; !ok || (action != actionAllow && action != actionDeny && !(model && action == actionRedact)) {
				return false
			}
		}
		return true
	}
	for _, destination := range wire.Models {
		if !validBaseURL(destination.URL, false) || strings.HasSuffix(destination.URL, "/") || len(destination.Models) == 0 {
			return ErrConfig
		}
		for _, actions := range destination.Models {
			if !validActions(actions, true) {
				return ErrConfig
			}
		}
	}
	for action, destinations := range wire.Effects {
		if !plan.ValidID(action) || len(destinations) == 0 {
			return ErrConfig
		}
		for url, actions := range destinations {
			if len(url) > 2048 || !(effect.Target{URL: url, Strategy: "manual"}).Valid() || !validActions(actions, false) {
				return ErrConfig
			}
		}
	}
	*g = governanceConfig{rules, wire.Models, wire.Effects}
	return nil
}

func (c *config) installGovernance() bool {
	if len(c.Governance.rules) == 0 {
		return true
	}
	for account, destination := range c.Governance.models {
		g, ok := c.Accounts[account]
		if !ok {
			return false
		}
		for model := range destination.Models {
			if !g.allows(model) {
				return false
			}
		}
	}
	for name, g := range c.Accounts {
		destination := c.Governance.models[name]
		g.governance.rules = c.Governance.rules
		if g.URL == destination.URL {
			g.governance.models = destination.Models
		}
		c.Accounts[name] = g
	}
	return true
}

type modelGovernance struct {
	rules  []classRule
	models map[string]classActions
}

func (g modelGovernance) same(other modelGovernance) bool {
	return slices.EqualFunc(g.rules, other.rules, func(a, b classRule) bool {
		return a.name == b.name && a.pattern.String() == b.pattern.String()
	}) && maps.EqualFunc(g.models, other.models, maps.Equal[classActions, classActions])
}

func (g modelGovernance) bind(models []string, write func(string)) {
	if len(g.rules) == 0 {
		return // Keep existing bindings valid until governance is enabled.
	}
	write("")
	write("data-governance-v1")
	for _, rule := range g.rules {
		write(rule.name)
		write(rule.pattern.String())
	}
	write("")
	for _, name := range models {
		if actions, ok := g.models[name]; ok {
			write(name)
			for _, rule := range g.rules {
				write(actions[rule.name])
			}
		}
	}
}

// CheckEffect checks the exact approved JSON body without changing it. A class
// must be explicitly allowed for this action and URL; a model policy never
// grants effect authority. The caller must still authorize the actual effect.
func CheckEffect(root *os.Root, action, destination string, body []byte) error {
	c, err := load(root)
	if err != nil {
		return err
	}
	if len(c.Governance.rules) == 0 {
		return nil
	}
	if len(body) > plan.MaxInput || jsontext.Value(body).Kind() != '{' {
		return ErrGovernanceBlocked
	}
	actions := c.Governance.effects[action][destination]
	for _, rule := range c.Governance.rules {
		if actions[rule.name] != actionAllow && rule.pattern.Match(body) {
			return ErrGovernanceBlocked
		}
	}
	d := jsontext.NewDecoder(bytes.NewReader(body))
	for {
		token, err := d.ReadToken()
		if err != nil {
			return ErrGovernanceBlocked
		}
		if (token.Kind() == '"' || token.Kind() == '0') && blockedEffectValue(c.Governance.rules, actions, token.String()) {
			return ErrGovernanceBlocked
		}
		if d.StackDepth() == 0 {
			if _, err := d.ReadToken(); err != io.EOF {
				return ErrGovernanceBlocked
			}
			return nil
		}
	}
}

func blockedEffectValue(rules []classRule, actions classActions, text string) bool {
	for _, rule := range rules {
		if actions[rule.name] != actionAllow && rule.pattern.MatchString(text) {
			return true
		}
	}
	return false
}
