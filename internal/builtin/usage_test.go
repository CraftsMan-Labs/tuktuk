package builtin

import (
	"os"
	"strings"
	"testing"

	"tuktuk/internal/model"
)

func TestUsageMonitorEmptyAndDisabled(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	h := Host{Root: root}
	if err := root.WriteFile("usage-pricing.json", []byte(`{"usd_per_million":{"secret-config-marker":{"input":1,"output":1}}}`), 0644); err != nil {
		t.Fatal(err)
	}
	usagePlugin.SetEnabled(h, true)
	t.Cleanup(func() { usagePlugin.SetEnabled(h, false) })
	page, err := usagePlugin.Open(t.Context(), h, Request{Op: "open"})
	if err != nil || !strings.Contains(page.Text, "invalid or not private") || !strings.Contains(page.Text, "No provider POST attempts") || strings.Contains(page.Text, "secret-config-marker") {
		t.Fatalf("private configuration or empty state handled incorrectly: %q, %v", page.Text, err)
	}
	for _, req := range []Request{{Op: "reset"}, {Op: "open", Key: "arbitrary"}, {Op: "open", Input: "arbitrary"}} {
		if _, err := usagePlugin.Open(t.Context(), h, req); err == nil {
			t.Fatal("accepted arbitrary monitor request")
		}
	}
	usagePlugin.SetEnabled(h, false)
	if _, err := usagePlugin.Open(t.Context(), h, Request{Op: "open"}); err == nil {
		t.Fatal("disabled monitor returned data")
	}
}

func TestUsageMonitorRendersUnknownSeparatelyFromZero(t *testing.T) {
	var text strings.Builder
	usageTotalsText(&text, "All models", model.UsageTotals{
		Attempts:  2,
		Input:     model.UsageMetric{Tokens: 10, Unknown: 1},
		CacheRead: model.UsageMetric{Unknown: 2},
		Reported:  1,
		Unpriced:  1,
	})
	for _, want := range []string{"Input: at least 10 tokens (1 attempts with missing data)", "Output: 0 tokens", "Cache read: unknown (2 attempts)", "Reported cost: $0 USD", "Unknown cost: 1 attempts"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("missing %q in %q", want, text.String())
		}
	}
}
