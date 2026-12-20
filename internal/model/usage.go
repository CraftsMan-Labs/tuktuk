package model

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"math"
	"math/bits"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"tuktuk/internal/home"
	"tuktuk/internal/plan"
)

const (
	usagePricingFile = "usage-pricing.json"
	maxUsageRows     = 64
	maxUsageDollars  = 1e9
)

// UsageMetric sums provider-reported tokens and counts attempts without a
// complete number for this metric. Anthropic input may include partial totals.
type UsageMetric struct {
	Tokens  uint64
	Unknown uint64
	Clamped bool
}

// UsageTotals separates actual telemetry, price estimates and unknown costs.
type UsageTotals struct {
	Attempts                             uint64
	Input, Output, CacheRead, CacheWrite UsageMetric
	ReportedUSD, EstimatedUSD            float64
	Reported, Estimated, Unpriced        uint64
}

// UsageRow identifies the configured account and model, not provider identities.
type UsageRow struct {
	Account, Model, Mode string
	UsageTotals
}

// UsageSnapshot is an in-memory view from the most recent enable to Now.
type UsageSnapshot struct {
	Since, Now      time.Time
	Pricing         string
	CompletionUsage bool
	Total, Other    UsageTotals
	Rows            []UsageRow
}

type usageRates struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
}

type usagePricing struct {
	USDPerMillion   map[string]usageRates `json:"usd_per_million"`
	CompletionUsage *bool                 `json:"chat_completions_include_usage"`
}

func readUsagePricing(root *os.Root) (usagePricing, string) {
	raw, err := home.ReadPrivateConfig(root, usagePricingFile)
	if errors.Is(err, fs.ErrNotExist) {
		return usagePricing{}, "missing"
	}
	var config *usagePricing
	if err != nil || json.Unmarshal(raw, &config, json.RejectUnknownMembers(true)) != nil || config == nil {
		return usagePricing{}, "invalid"
	}
	for name, rates := range config.USDPerMillion {
		if !plan.ValidModelName(name) || rates.Input == nil || rates.Output == nil {
			return usagePricing{}, "invalid"
		}
		for _, rate := range [...]*float64{rates.Input, rates.Output, rates.CacheRead, rates.CacheWrite} {
			if rate != nil && (*rate < 0 || *rate > maxUsageDollars || math.IsNaN(*rate)) {
				return usagePricing{}, "invalid"
			}
		}
	}
	return *config, "loaded"
}

type usageKey struct{ account, model, mode string }

type usageSession struct {
	since           time.Time
	pricing         string
	completionUsage bool
	rates           map[string]usageRates
	total, other    UsageTotals
	rows            map[usageKey]*UsageTotals
}

// Root handles are owned by their service. Only enabled handles are registered;
// a new enable creates a distinct generation even for the same service.
var usageSessions = struct {
	sync.Mutex
	homes map[*os.Root]*usageSession
}{homes: make(map[*os.Root]*usageSession)}

// SetUsageEnabled starts or discards the service's usage collection window.
func SetUsageEnabled(root *os.Root, enabled bool) {
	if enabled {
		pricing, status := readUsagePricing(root)
		usageSessions.Lock()
		defer usageSessions.Unlock()
		if usageSessions.homes[root] == nil {
			usageSessions.homes[root] = &usageSession{
				since: time.Now(), pricing: status, rates: pricing.USDPerMillion,
				completionUsage: status != "invalid" && (pricing.CompletionUsage == nil || *pricing.CompletionUsage),
				rows:            make(map[usageKey]*UsageTotals),
			}
		}
		return
	}
	usageSessions.Lock()
	if current := usageSessions.homes[root]; current != nil {
		current.rows = nil
		current.total, current.other = UsageTotals{}, UsageTotals{}
		delete(usageSessions.homes, root)
	}
	usageSessions.Unlock()
}

func getUsageSession(root *os.Root) *usageSession {
	usageSessions.Lock()
	defer usageSessions.Unlock()
	return usageSessions.homes[root]
}

// ReadUsage returns false if this service is not collecting usage.
func ReadUsage(root *os.Root) (UsageSnapshot, bool) {
	usageSessions.Lock()
	current := usageSessions.homes[root]
	if current == nil {
		usageSessions.Unlock()
		return UsageSnapshot{}, false
	}
	out := UsageSnapshot{
		Since: current.since, Now: time.Now(), Pricing: current.pricing,
		CompletionUsage: current.completionUsage, Total: current.total, Other: current.other,
		Rows: make([]UsageRow, 0, len(current.rows)),
	}
	for key, totals := range current.rows {
		out.Rows = append(out.Rows, UsageRow{key.account, key.model, key.mode, *totals})
	}
	usageSessions.Unlock()
	slices.SortFunc(out.Rows, func(a, b UsageRow) int {
		if c := strings.Compare(a.Account, b.Account); c != 0 {
			return c
		}
		if c := strings.Compare(a.Model, b.Model); c != 0 {
			return c
		}
		return strings.Compare(a.Mode, b.Mode)
	})
	return out, true
}

func (s *usageSession) record(root *os.Root, key usageKey, usage usageSample) {
	usageSessions.Lock()
	defer usageSessions.Unlock()
	if usageSessions.homes[root] != s {
		return
	}
	reported := usage.cost.known
	estimate, estimated := 0.0, false
	if !reported {
		if rates, ok := s.rates[key.model]; ok {
			estimate, estimated = usage.estimate(rates, key.mode == "anthropic")
		}
	}
	row := s.rows[key]
	if row == nil {
		row = &s.other
		if len(s.rows) < maxUsageRows {
			row = new(UsageTotals)
			s.rows[key] = row
		}
	}
	for _, totals := range [...]*UsageTotals{&s.total, row} {
		totals.Attempts++
		input := usage.input
		if key.mode == "anthropic" {
			input.value += usage.cacheRead.value + usage.cacheWrite.value
			input.known = input.known && usage.cacheRead.known && usage.cacheWrite.known
		}
		totals.Input.add(input)
		totals.Output.add(usage.output)
		totals.CacheRead.add(usage.cacheRead)
		totals.CacheWrite.add(usage.cacheWrite)
		switch {
		case reported:
			totals.Reported++
			totals.ReportedUSD += usage.cost.value
		case estimated:
			totals.Estimated++
			totals.EstimatedUSD += estimate
		default:
			totals.Unpriced++
		}
	}
}

func (m *UsageMetric) add(n usageCount) {
	if !n.known {
		m.Unknown++
	}
	if sum, carry := bits.Add64(m.Tokens, n.value, 0); carry != 0 {
		m.Tokens = math.MaxUint64
		m.Clamped = true
	} else {
		m.Tokens = sum
	}
}

func (s usageSample) estimate(r usageRates, separateCache bool) (float64, bool) {
	if !s.input.known || !s.output.known {
		return 0, false
	}
	if !separateCache && s.cacheRead.value+s.cacheWrite.value > s.input.value {
		return 0, false
	}
	ordinary := s.input.value
	var cacheCost float64
	for _, cache := range [...]struct {
		count usageCount
		rate  *float64
	}{{s.cacheRead, r.CacheRead}, {s.cacheWrite, r.CacheWrite}} {
		if separateCache {
			switch {
			case cache.count.known && cache.count.value == 0, cache.rate != nil && *cache.rate == 0:
			case cache.count.known && cache.rate != nil:
				cacheCost += float64(cache.count.value) * *cache.rate
			default:
				return 0, false
			}
			continue
		}
		if cache.rate == nil || *cache.rate == *r.Input {
			continue // The inclusive input rate covers this component.
		}
		if !cache.count.known || cache.count.value > ordinary {
			return 0, false
		}
		ordinary -= cache.count.value
		cacheCost += float64(cache.count.value) * *cache.rate
	}
	return (float64(ordinary)*(*r.Input) + float64(s.output.value)*(*r.Output) + cacheCost) / 1e6, true
}
