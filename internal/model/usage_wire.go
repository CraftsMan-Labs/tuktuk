package model

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strconv"
)

const maxUsageTokens = 1_000_000_000_000

type usageCount struct {
	value uint64
	known bool
}

func (n *usageCount) UnmarshalJSON(raw []byte) error {
	if value, err := strconv.ParseUint(string(raw), 10, 64); err == nil && value <= maxUsageTokens {
		*n = usageCount{value: value, known: true}
	}
	return nil
}

type usageCost struct {
	value float64
	known bool
}

func (c *usageCost) UnmarshalJSON(raw []byte) error {
	if value, err := strconv.ParseFloat(string(raw), 64); err == nil && value >= 0 && value <= maxUsageDollars {
		*c = usageCost{value: value, known: true}
	}
	return nil
}

type usageSample struct {
	input, output, cacheRead, cacheWrite usageCount
	cost                                 usageCost
}

type usageFormat uint8

const (
	usageResponses usageFormat = iota
	usageCompletions
	usageAnthropic
	usageAnthropicStart
)

type usageDetails struct {
	Cached     usageCount `json:"cached_tokens"`
	CacheWrite usageCount `json:"cache_write_tokens"`
}

func (s *usageSample) capture(raw jsontext.Value, format usageFormat) {
	if s == nil || raw == nil {
		return
	}
	var w struct {
		Input          usageCount     `json:"input_tokens"`
		Output         usageCount     `json:"output_tokens"`
		Prompt         usageCount     `json:"prompt_tokens"`
		Completion     usageCount     `json:"completion_tokens"`
		CacheRead      usageCount     `json:"cache_read_input_tokens"`
		CacheWrite     usageCount     `json:"cache_creation_input_tokens"`
		PromptCacheHit usageCount     `json:"prompt_cache_hit_tokens"`
		InputDetails   jsontext.Value `json:"input_tokens_details"`
		PromptDetails  jsontext.Value `json:"prompt_tokens_details"`
		Cost           usageCost      `json:"cost"`
		CostUSD        usageCost      `json:"cost_usd"`
		Currency       jsontext.Value `json:"currency"`
	}
	if json.Unmarshal(raw, &w) != nil {
		return
	}
	input, output := w.Input, w.Output
	read, write := w.CacheRead, w.CacheWrite
	if format == usageResponses || format == usageCompletions {
		details := w.InputDetails
		if format == usageCompletions {
			input, output, details = w.Prompt, w.Completion, w.PromptDetails
		}
		var d usageDetails
		if details != nil && json.Unmarshal(details, &d) == nil {
			read = knownCount(d.Cached, read)
			write = knownCount(d.CacheWrite, write)
		}
		read = knownCount(read, w.PromptCacheHit)
	}
	s.input = knownCount(input, s.input)
	s.cacheRead = knownCount(read, s.cacheRead)
	s.cacheWrite = knownCount(write, s.cacheWrite)
	if format == usageAnthropicStart {
		return // The first frame is not a final output or cost report.
	}
	s.output = knownCount(output, s.output)
	if w.CostUSD.known {
		s.cost = w.CostUSD
	} else if w.Cost.known {
		switch string(w.Currency) {
		case "", "null", `"USD"`, `"usd"`:
			s.cost = w.Cost
		}
	}
}

func knownCount(primary, fallback usageCount) usageCount {
	if primary.known {
		return primary
	}
	return fallback
}
