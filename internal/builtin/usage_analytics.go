package builtin

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"tuktuk/internal/home"
	"tuktuk/internal/model"
)

const (
	usageBudgetFile  = "usage-budgets.json"
	usageHistoryFile = "usage-history.json"
	usageHistorySize = 12
	usageRowsPerPage = 8
)

var usageHistoryError = errors.New("cannot access private usage-history.json; check that it is intact and private")

type usageBudget struct {
	Version  int     `json:"version"`
	Attempts uint64  `json:"attempts,omitempty"`
	Tokens   uint64  `json:"tokens,omitempty"`
	USD      float64 `json:"usd,omitempty"`
	History  bool    `json:"history,omitempty"`
}

func readUsageBudget(root *os.Root) (usageBudget, bool) {
	var b usageBudget
	raw, err := home.ReadPrivateConfig(root, usageBudgetFile)
	if errors.Is(err, fs.ErrNotExist) {
		return b, true
	}
	if err != nil || json.Unmarshal(raw, &b, json.RejectUnknownMembers(true)) != nil || b.Version != 1 || b.USD < 0 || b.USD > 1e9 {
		return usageBudget{}, false
	}
	return b, true
}

func usageBudgetText(text *strings.Builder, totals model.UsageTotals, b usageBudget) {
	if b.Attempts == 0 && b.Tokens == 0 && b.USD == 0 {
		return
	}
	text.WriteString("\nCurrent-window budgets (advisory; do not block requests):\n")
	if limit := b.Attempts; limit != 0 {
		fmt.Fprintf(text, "  Attempts: %d / %d — ", totals.Attempts, limit)
		usageBudgetCount(text, totals.Attempts, limit, false)
	}
	if limit := b.Tokens; limit != 0 {
		tokens, overflow := usageAddTokens(totals.Input.Tokens, totals.Output.Tokens)
		incomplete := overflow || totals.Input.Clamped || totals.Output.Clamped || totals.Input.Unknown != 0 || totals.Output.Unknown != 0
		prefix := ""
		if incomplete {
			prefix = "at least "
		}
		fmt.Fprintf(text, "  Input + output tokens: %s%d / %d — ", prefix, tokens, limit)
		usageBudgetCount(text, tokens, limit, incomplete)
	}
	if limit := b.USD; limit != 0 {
		reported, estimated := totals.ReportedUSD, totals.EstimatedUSD
		fmt.Fprintf(text, "  Cost: $%.8g reported + $%.8g estimated / $%.8g USD — ", reported, estimated, limit)
		switch {
		case reported >= limit:
			text.WriteString("reached by reported costs\n")
		case reported+estimated >= limit:
			text.WriteString("possibly reached (includes estimates)\n")
		case totals.Unpriced != 0:
			text.WriteString("remaining unknown (unpriced attempts)\n")
		case totals.Estimated != 0:
			fmt.Fprintf(text, "$%.8g estimated remaining\n", limit-(reported+estimated))
		default:
			fmt.Fprintf(text, "$%.8g remaining\n", limit-reported)
		}
	}
}

func usageBudgetCount(text *strings.Builder, value, limit uint64, incomplete bool) {
	switch {
	case value >= limit:
		text.WriteString("reached\n")
	case incomplete:
		text.WriteString("remaining unknown (incomplete telemetry)\n")
	default:
		fmt.Fprintf(text, "%d remaining\n", limit-value)
	}
}

func usageAddTokens(a, b uint64) (uint64, bool) {
	if sum := a + b; sum >= a {
		return sum, false
	}
	return math.MaxUint64, true
}

type usageGroup struct {
	label string
	model.UsageTotals
}

func usageGroups(snapshot model.UsageSnapshot, kind string) []usageGroup {
	groups := make([]usageGroup, 0, len(snapshot.Rows))
	var index map[string]int
	if kind != "pairs" {
		index = make(map[string]int)
	}
	for _, row := range snapshot.Rows {
		var label string
		switch kind {
		case "accounts":
			label = row.Account
		case "models":
			label = row.Model
		case "protocols":
			label = row.Mode
		case "pairs":
			label = row.Account + " / " + row.Model + " (" + row.Mode + ")"
		}
		i, found := index[label]
		if !found {
			if index != nil {
				index[label] = len(groups)
			}
			groups = append(groups, usageGroup{label, row.UsageTotals})
			continue
		}
		group := &groups[i].UsageTotals
		group.Attempts += row.Attempts
		group.Reported += row.Reported
		group.ReportedUSD += row.ReportedUSD
		group.Estimated += row.Estimated
		group.EstimatedUSD += row.EstimatedUSD
		group.Unpriced += row.Unpriced
		for _, metric := range [...]struct {
			to   *model.UsageMetric
			from model.UsageMetric
		}{{&group.Input, row.Input}, {&group.Output, row.Output}, {&group.CacheRead, row.CacheRead}, {&group.CacheWrite, row.CacheWrite}} {
			tokens, clamped := usageAddTokens(metric.to.Tokens, metric.from.Tokens)
			metric.to.Tokens = tokens
			metric.to.Clamped = metric.to.Clamped || metric.from.Clamped || clamped
			metric.to.Unknown += metric.from.Unknown
		}
	}
	slices.SortFunc(groups, func(a, b usageGroup) int {
		switch {
		case a.Attempts > b.Attempts:
			return -1
		case a.Attempts < b.Attempts:
			return 1
		}
		return strings.Compare(a.label, b.label)
	})
	if snapshot.Other.Attempts != 0 {
		groups = append(groups, usageGroup{"Other account/model pairs (not attributed)", snapshot.Other})
	}
	return groups
}

func usageAnalyticsPage(snapshot model.UsageSnapshot, kind string, offset int) Page {
	groups := usageGroups(snapshot, kind)
	var text strings.Builder
	fmt.Fprintf(&text, "Usage by %s (%s to %s UTC)\n\nSorted by attempts. Reported and estimated costs are distinct; missing telemetry is not zero.\n", kind, snapshot.Since.UTC().Format(time.RFC3339), snapshot.Now.UTC().Format(time.RFC3339))
	if snapshot.Other.Attempts != 0 {
		text.WriteString("The monitor's row limit was reached; totals not attributable to a group appear under Other.\n")
	}
	page := Page{Actions: []Action{{Label: "Back to usage", Op: "open"}}}
	if offset >= len(groups) {
		text.WriteString("No usage on this page yet.\n")
	} else {
		for _, group := range groups[offset:min(offset+usageRowsPerPage, len(groups))] {
			usageTotalsText(&text, group.label, group.UsageTotals)
		}
	}
	if offset != 0 {
		page.Actions = append(page.Actions, Action{Label: "Previous page", Op: kind, Key: strconv.Itoa(offset - usageRowsPerPage)})
	}
	if offset+usageRowsPerPage < len(groups) {
		page.Actions = append(page.Actions, Action{Label: "Next page", Op: kind, Key: strconv.Itoa(offset + usageRowsPerPage)})
	}
	page.Text = text.String()
	return page
}

type usageWindow struct {
	Since time.Time         `json:"since"`
	Until time.Time         `json:"until"`
	Total model.UsageTotals `json:"total"`
}

type usageHistory struct {
	Version  int           `json:"version"`
	Revision string        `json:"revision"`
	Windows  []usageWindow `json:"windows"`
}

func readUsageHistory(root *os.Root) (usageHistory, error) {
	var history usageHistory
	raw, err := home.ReadPrivateConfig(root, usageHistoryFile)
	if errors.Is(err, fs.ErrNotExist) {
		return usageHistory{Version: 1, Revision: "none"}, nil
	}
	if err != nil || len(raw) > 16<<10 || json.Unmarshal(raw, &history, json.RejectUnknownMembers(true)) != nil || history.Version != 1 ||
		len(history.Revision) != 32 || strings.IndexFunc(history.Revision, func(r rune) bool { return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') }) >= 0 || len(history.Windows) > usageHistorySize {
		return history, usageHistoryError
	}
	for i, w := range history.Windows {
		t := w.Total
		if w.Since.IsZero() || w.Until.Before(w.Since) || i > 0 && !w.Since.Before(history.Windows[i-1].Since) ||
			t.Attempts == 0 || t.Reported > t.Attempts || t.Estimated > t.Attempts-t.Reported || t.Unpriced != t.Attempts-t.Reported-t.Estimated ||
			t.EstimatedUSD < 0 || t.ReportedUSD < 0 || t.Reported == 0 && t.ReportedUSD != 0 || t.Estimated == 0 && t.EstimatedUSD != 0 ||
			t.Input.Unknown > t.Attempts || t.Output.Unknown > t.Attempts || t.CacheRead.Unknown > t.Attempts || t.CacheWrite.Unknown > t.Attempts {
			return history, usageHistoryError
		}
	}
	return history, nil
}

func (h usageHistory) key(snapshot model.UsageSnapshot) string {
	return fmt.Sprintf("%s|%d|%d", h.Revision, snapshot.Since.UnixNano(), snapshot.Total.Attempts)
}

func (h usageHistory) hasWindow(since time.Time) bool {
	return slices.ContainsFunc(h.Windows, func(w usageWindow) bool { return w.Since.Equal(since) })
}

func (h *usageHistory) capture(snapshot model.UsageSnapshot) {
	w := usageWindow{Since: snapshot.Since.UTC(), Until: snapshot.Now.UTC(), Total: snapshot.Total}
	if i := slices.IndexFunc(h.Windows, func(prior usageWindow) bool { return prior.Since.Equal(w.Since) }); i >= 0 {
		h.Windows[i] = w
		return
	}
	i, _ := slices.BinarySearchFunc(h.Windows, w.Since, func(prior usageWindow, since time.Time) int {
		return since.Compare(prior.Since)
	})
	h.Windows = slices.Insert(h.Windows, i, w)
	if len(h.Windows) > usageHistorySize {
		h.Windows = h.Windows[:usageHistorySize]
	}
}

func saveUsageHistory(ctx context.Context, root *os.Root, h *usageHistory) error {
	h.Revision = home.Token(16)
	raw, err := json.Marshal(h)
	if err != nil {
		return usageHistoryError
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := home.Atomic(root, usageHistoryFile, raw); err != nil {
		return usageHistoryError
	}
	return nil
}

func usageHistoryPage(h usageHistory, message string) Page {
	var text strings.Builder
	text.WriteString("Usage history\n\nOnly explicitly saved, service-wide totals are recorded. No account, model, prompt or tool data is stored in usage history. Saved windows can overlap after a clock adjustment; these snapshots are not combined.\n")
	page := Page{Actions: []Action{{Label: "Back to usage", Op: "open"}}}
	if message != "" {
		text.WriteString("\n" + message + "\n")
	}
	if len(h.Windows) == 0 {
		text.WriteString("\nNo usage windows saved.\n")
	} else {
		for _, w := range h.Windows {
			usageTotalsText(&text, w.Since.Format(time.RFC3339)+" to "+w.Until.Format(time.RFC3339)+" UTC", w.Total)
		}
		page.Actions = append(page.Actions, Action{Label: "Clear usage history", Op: "clear-history", Key: h.Revision, Confirm: "Permanently clear all saved usage windows? Current counters and budgets are unchanged."})
	}
	page.Text = text.String()
	return page
}
