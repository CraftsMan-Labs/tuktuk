package builtin

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"tuktuk/internal/home"
	"tuktuk/internal/model"
)

func TestUsageAnalyticsPreservesMissingDataAndClamping(t *testing.T) {
	snapshot := model.UsageSnapshot{
		Rows: []model.UsageRow{
			{Account: "alpha", Model: "one", Mode: "local", UsageTotals: model.UsageTotals{Attempts: 1, Input: model.UsageMetric{Tokens: math.MaxUint64 - 1}, Reported: 1, ReportedUSD: 1}},
			{Account: "alpha", Model: "two", Mode: "local", UsageTotals: model.UsageTotals{Attempts: 2, Input: model.UsageMetric{Tokens: 2, Unknown: 1}, Estimated: 1, EstimatedUSD: 0.5, Unpriced: 1}},
		},
		Other: model.UsageTotals{Attempts: 1, Unpriced: 1},
	}
	group := usageGroups(snapshot, "accounts")
	if len(group) != 2 || group[0].label != "alpha" || group[0].Attempts != 3 || group[1].Attempts != 1 {
		t.Fatalf("wrong attribution: %+v", group)
	}
	page := usageAnalyticsPage(snapshot, "accounts", 0)
	for _, want := range []string{"at least 18446744073709551615 tokens (1 attempts with missing data)", "Reported cost: $1 USD", "Estimated cost: $0.5 USD", "Unknown cost: 1 attempts", "Other account/model pairs (not attributed)"} {
		if !strings.Contains(page.Text, want) {
			t.Errorf("missing %q in %q", want, page.Text)
		}
	}
	var text strings.Builder
	usageBudgetText(&text, group[0].UsageTotals, usageBudget{Attempts: 3, Tokens: 400, USD: 5})
	for _, want := range []string{"Attempts: 3 / 3 — reached", "400 — reached", "remaining unknown (unpriced attempts)"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("missing %q in %q", want, text.String())
		}
	}
	text.Reset()
	usageBudgetText(&text, model.UsageTotals{Attempts: 1, Input: model.UsageMetric{Unknown: 1}, Estimated: 1, EstimatedUSD: 5}, usageBudget{Tokens: 100, USD: 5})
	if !strings.Contains(text.String(), "remaining unknown (incomplete telemetry)") || !strings.Contains(text.String(), "possibly reached (includes estimates)") {
		t.Errorf("incomplete and estimated usage misrepresented: %s", text.String())
	}
}

func TestUsageHistoryOnlyPersistsReviewedWindowsWhileOptedIn(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "")
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/models":
			io.WriteString(w, `{"data":[{"id":"fixture-model"}]}`)
		case "POST /v1/responses":
			io.WriteString(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":100,"output_tokens":20,"cost":0.25}}`)
		default:
			t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(provider.Close)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := Host{Root: root}
	usagePlugin.SetEnabled(host, true)
	t.Cleanup(func() {
		usagePlugin.SetEnabled(host, false)
		root.Close()
	})
	setFile := func(name, value string) {
		t.Helper()
		if err := home.Atomic(root, name, []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	setFile("models.json", fmt.Sprintf(`{"accounts":{"fixture-account":{"mode":"local","url":%q,"models":["fixture-model"]}}}`, provider.URL+"/v1"))
	const budget = `{"version":1,"attempts":1,"tokens":200,"usd":1,"history":true}`
	setFile(usageBudgetFile, budget)
	accounts, err := model.List(t.Context(), root)
	if err != nil || len(accounts) != 1 || accounts[0].Status != "ready" {
		t.Fatalf("model discovery = %+v, %v", accounts, err)
	}
	infer := func() {
		t.Helper()
		if _, err := model.Infer(t.Context(), root, model.TextRequest{Account: "fixture-account", Model: "fixture-model", Prompt: "synthetic prompt", Binding: accounts[0].Binding}); err != nil {
			t.Fatal(err)
		}
	}
	open := func(req Request) Page {
		t.Helper()
		page, err := usagePlugin.Open(t.Context(), host, req)
		if err != nil {
			t.Fatalf("%s: %v", req.Op, err)
		}
		return page
	}
	review := func(page Page, op string) Request {
		t.Helper()
		for _, action := range page.Actions {
			if action.Op == op && action.Confirm != "" {
				return Request{Op: op, Key: action.Key}
			}
		}
		t.Fatalf("missing confirmed %s action: %q", op, page.Text)
		return Request{}
	}
	infer()
	first := open(Request{Op: "open"})
	if !strings.Contains(first.Text, "Attempts: 1 / 1 — reached") || !strings.Contains(first.Text, "120 / 200 — 80 remaining") {
		t.Fatalf("advisory budgets missed metered inference: %q", first.Text)
	}
	if _, err := root.Stat(usageHistoryFile); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("usage wrote history without a save action: %v", err)
	}
	stale := review(first, "save-window")
	infer()
	if _, err := usagePlugin.Open(t.Context(), host, stale); err == nil {
		t.Fatal("accepted stale review after another provider attempt")
	}
	saved := open(review(open(Request{Op: "open"}), "save-window"))
	if !strings.Contains(saved.Text, "2 provider POST attempts") || strings.Contains(saved.Text, "fixture-model") || strings.Contains(saved.Text, "fixture-account") {
		t.Fatalf("history did not persist only reviewed totals: %q", saved.Text)
	}
	usagePlugin.SetEnabled(host, false)
	usagePlugin.SetEnabled(host, true)
	setFile(usageBudgetFile, `{"version":1,"history":false}`)
	clear := review(saved, "clear-history")
	if _, err := usagePlugin.Open(t.Context(), host, clear); err == nil {
		t.Fatal("mutated usage history after opt-out")
	}
	setFile(usageBudgetFile, budget)
	if page := open(Request{Op: "history"}); !strings.Contains(page.Text, "2 provider POST attempts") {
		t.Fatalf("history lost after collection stopped: %q", page.Text)
	}
	if page := open(clear); !strings.Contains(page.Text, "No usage windows saved.") {
		t.Fatalf("cleared history still visible: %q", page.Text)
	}
}
