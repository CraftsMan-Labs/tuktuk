package builtin

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"tuktuk/internal/model"
)

var usagePlugin = Plugin{
	ID:          "usage",
	Title:       "Usage monitor",
	Permission:  "usage:monitor",
	Description: "View provider usage, advisory budgets and optional saved analytics.",
	Open:        openUsage,
	SetEnabled:  setUsageMonitorEnabled,
}

// Serialize history updates and monitor revocation. History is never written
// by collection or enable/disable; each write requires a reviewed action.
var usageMonitorMu sync.Mutex

func setUsageMonitorEnabled(host Host, enabled bool) {
	usageMonitorMu.Lock()
	defer usageMonitorMu.Unlock()
	model.SetUsageEnabled(host.Root, enabled)
}

func openUsage(ctx context.Context, host Host, request Request) (Page, error) {
	if request.Input != "" || len(request.Key) > 128 {
		return Page{}, ErrInvalid
	}
	usageMonitorMu.Lock()
	defer usageMonitorMu.Unlock()
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	snapshot, ok := model.ReadUsage(host.Root)
	if !ok {
		return Page{}, errors.New("Usage monitor is disabled")
	}
	switch request.Op {
	case "accounts", "models", "protocols", "pairs":
		var offset int
		if request.Key != "" {
			value, err := strconv.Atoi(request.Key)
			if err != nil || value <= 0 || value > len(snapshot.Rows) || value%usageRowsPerPage != 0 {
				return Page{}, ErrInvalid
			}
			offset = value
		}
		return usageAnalyticsPage(snapshot, request.Op, offset), nil
	case "open", "history":
		if request.Key != "" {
			return Page{}, ErrInvalid
		}
	case "save-window", "clear-history":
	default:
		return Page{}, ErrInvalid
	}
	budget, budgetOK := readUsageBudget(host.Root)
	if request.Op != "open" && !budget.History {
		return Page{}, errors.New("saved usage history is disabled; explicitly opt in in usage-budgets.json")
	}
	var history usageHistory
	var historyErr error
	if budget.History {
		history, historyErr = readUsageHistory(host.Root)
	}
	if request.Op != "open" {
		if historyErr != nil {
			return Page{}, historyErr
		}
		switch request.Op {
		case "history":
			return usageHistoryPage(history, ""), nil
		case "save-window":
			if request.Key != history.key(snapshot) || snapshot.Total.Attempts == 0 || snapshot.Now.UTC().Before(snapshot.Since.UTC()) {
				return Page{}, errors.New("usage window changed; return to usage and review the current totals")
			}
			history.capture(snapshot)
			if !history.hasWindow(snapshot.Since) {
				return Page{}, errors.New("this usage window is older than all retained windows")
			}
			if err := saveUsageHistory(ctx, host.Root, &history); err != nil {
				return Page{}, err
			}
			return usageHistoryPage(history, "Usage window saved."), nil
		case "clear-history":
			if request.Key != history.Revision || len(history.Windows) == 0 {
				return Page{}, errors.New("usage history changed; reopen it to review")
			}
			history.Windows = nil
			if err := saveUsageHistory(ctx, host.Root, &history); err != nil {
				return Page{}, err
			}
			return usageHistoryPage(history, "Usage history cleared."), nil
		}
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Usage monitor\n%s to %s (UTC)\n", snapshot.Since.UTC().Format(time.RFC3339), snapshot.Now.UTC().Format(time.RFC3339))
	text.WriteString("Live totals for this TukTuk service. Disabling or restarting clears the live window, not explicitly saved windows.\n")
	switch snapshot.Pricing {
	case "missing":
		text.WriteString("Optional estimates: create usage-pricing.json in the TukTuk home with permissions 0600, then disable and re-enable the monitor. Example:\n")
		text.WriteString("{\"usd_per_million\":{\"your-model-id\":{\"input\":2,\"output\":8,\"cache_read\":0.5,\"cache_write\":2.5}}}\n")
	case "invalid":
		text.WriteString("usage-pricing.json is invalid or not private. Fix it, then disable and re-enable the monitor. Only provider-reported costs are shown until then.\n")
	}
	if !snapshot.CompletionUsage {
		text.WriteString("Chat Completions stream usage is not requested; only usage the provider sends is counted.\n")
	}
	if !budgetOK {
		text.WriteString("\nusage-budgets.json is invalid or not private. Budgets and history are not available until it is fixed.\n")
	}
	text.WriteString("\nOptional budgets and history: create private usage-budgets.json (0600), for example:\n")
	text.WriteString("{\"version\":1,\"attempts\":200,\"tokens\":100000,\"usd\":5,\"history\":false}\n")
	text.WriteString("Omit limits or use zero to disable them. Set history to true to show explicit save and clear actions. Only the latest 12 windows are kept. Turn history off to hide it and prevent further writes; this does not erase saved windows.\n")
	usageBudgetText(&text, snapshot.Total, budget)
	page := Page{}
	if historyErr != nil {
		fmt.Fprintln(&text, historyErr)
	} else if budget.History {
		page.Actions = append(page.Actions, Action{Label: "Saved usage history", Op: "history"})
		if snapshot.Total.Attempts != 0 {
			label := "Save current usage window"
			if history.hasWindow(snapshot.Since) {
				label = "Update saved usage window"
			}
			page.Actions = append(page.Actions, Action{Label: label, Op: "save-window", Key: history.key(snapshot), Confirm: "Save the displayed all-model totals in private usage history? This replaces any snapshot of this window."})
		}
	}
	if snapshot.Total.Attempts == 0 {
		text.WriteString("\nNo provider POST attempts yet. Run a model-backed chat or workflow with the monitor enabled, then refresh.\n")
	} else {
		text.WriteString("\nInput totals include cache reads and writes where reported. Known subtotals exclude missing telemetry. Costs are not invoices.\n")
		usageTotalsText(&text, "All models", snapshot.Total)
		page.Actions = append(page.Actions,
			Action{Label: "Usage by account", Op: "accounts"},
			Action{Label: "Usage by model", Op: "models"},
			Action{Label: "Usage by protocol", Op: "protocols"},
			Action{Label: "Usage by account/model pair", Op: "pairs"})
	}
	page.Text = text.String()
	return page, nil
}

func usageTotalsText(text *strings.Builder, label string, totals model.UsageTotals) {
	fmt.Fprintf(text, "\n%s — %d provider POST attempts\n", label, totals.Attempts)
	for _, field := range [...]struct {
		name string
		data model.UsageMetric
	}{
		{"Input", totals.Input}, {"Output", totals.Output},
		{"Cache read", totals.CacheRead}, {"Cache write", totals.CacheWrite},
	} {
		switch {
		case field.data.Unknown == 0 && !field.data.Clamped:
			fmt.Fprintf(text, "  %s: %d tokens\n", field.name, field.data.Tokens)
		case field.data.Unknown == totals.Attempts && field.data.Tokens == 0:
			fmt.Fprintf(text, "  %s: unknown (%d attempts)\n", field.name, field.data.Unknown)
		case field.data.Unknown != 0:
			fmt.Fprintf(text, "  %s: at least %d tokens (%d attempts with missing data)\n", field.name, field.data.Tokens, field.data.Unknown)
		default:
			fmt.Fprintf(text, "  %s: at least %d tokens\n", field.name, field.data.Tokens)
		}
	}
	if totals.Reported != 0 {
		fmt.Fprintf(text, "  Reported cost: $%.8g USD (%d attempts)\n", totals.ReportedUSD, totals.Reported)
	}
	if totals.Estimated != 0 {
		fmt.Fprintf(text, "  Estimated cost: $%.8g USD (%d attempts)\n", totals.EstimatedUSD, totals.Estimated)
	}
	if totals.Unpriced != 0 {
		fmt.Fprintf(text, "  Unknown cost: %d attempts\n", totals.Unpriced)
	}
}
