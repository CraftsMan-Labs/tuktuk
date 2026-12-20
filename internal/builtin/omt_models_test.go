package builtin

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/home"
)

func TestOMTModelsPinsSelectionAndRechecksPolicy(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "")
	var contacts atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contacts.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(provider.Close)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := Host{Root: root}
	modelsPlugin.SetEnabled(host, true)
	t.Cleanup(func() {
		modelsPlugin.SetEnabled(host, false)
		root.Close()
	})
	setFile := func(name, value string) {
		t.Helper()
		if err := home.Atomic(root, name, []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	setFile("models.json", fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":%q,"models":["org/deep:v2","quick"]},"locked":{"mode":"api","key":"private-marker","models":["hidden-model"]}}}`, provider.URL))
	const config = `{"version":1,"roles":{"plan":"deep"},"presets":{"deep":{"account":"lab","model":"org/deep:v2","mode":"local","reasoning":"low"}},"reasoning":{"lab":{"org/deep:v2":["low","high"]}}}`
	setFile(omtModelsConfigFile, config)
	open := func(req Request) Page {
		t.Helper()
		page, err := modelsPlugin.Open(t.Context(), host, req)
		if err != nil {
			t.Fatalf("%s: %v", req.Op, err)
		}
		return page
	}
	open(Request{Op: "open"})
	catalog := open(Request{Op: "catalog"})
	if !strings.Contains(catalog.Text, "org/deep:v2") || strings.Contains(catalog.Text, "hidden-model") || strings.Contains(catalog.Text, "private-marker") {
		t.Fatalf("wrong catalog: %q", catalog.Text)
	}
	if _, err := root.Stat(omtModelsSelectionFile); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("opening wrote selection state: %v", err)
	}
	role := omtModelsAction(t, open(Request{Op: "roles"}), "Review plan")
	review := open(role)
	save := omtModelsAction(t, review, "Save with high reasoning preference")
	if !strings.Contains(review.Text, "lab / org/deep:v2 (local)") || !strings.Contains(review.Text, "not a grant or a provider option") {
		t.Fatalf("review hides exact destination or meaning: %q", review.Text)
	}

	setFile(omtModelsConfigFile, strings.ReplaceAll(config, "org/deep:v2", "quick"))
	if _, err := modelsPlugin.Open(t.Context(), host, save); !errors.Is(err, omtModelsStale) {
		t.Fatalf("stale role switched destination: %v", err)
	}
	setFile(omtModelsConfigFile, config)
	open(save)
	if _, err := modelsPlugin.Open(t.Context(), host, save); !errors.Is(err, omtModelsStale) {
		t.Fatalf("replayed save: %v", err)
	}
	if info, err := root.Stat(omtModelsSelectionFile); err != nil || info.Mode() != 0600 {
		t.Fatalf("selection not private: %v, %v", info, err)
	}
	modelsPlugin.SetEnabled(host, false)
	if _, err := resolveOMTModel(root, "selected"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("disabled preference was resolved: %v", err)
	}
	modelsPlugin.SetEnabled(host, true)
	want := omtModelSelection{Account: "lab", Model: "org/deep:v2", Mode: "local", Reasoning: "high"}
	if got, err := resolveOMTModel(root, "selected"); err != nil || got != want {
		t.Fatalf("selected after re-enable = %+v, %v; want %+v", got, err, want)
	}
	t.Setenv("TUKTUK_PROFILE", "air-gapped")
	if _, err := resolveOMTModel(root, "selected"); !errors.Is(err, omtModelsStale) {
		t.Fatalf("retained selection bypassed deployment: %v", err)
	}
	t.Setenv("TUKTUK_PROFILE", "")
	setFile("models.json", fmt.Sprintf(`{"profile":"connected","accounts":{"lab":{"mode":"custom","key":"private-marker","url":%q,"models":["org/deep:v2"]}}}`, provider.URL))
	if _, err := resolveOMTModel(root, "selected"); !errors.Is(err, omtModelsStale) {
		t.Fatalf("selection fell across billing modes: %v", err)
	}
	clear := omtModelsAction(t, open(Request{Op: "open"}), "Clear saved selection")
	open(clear)
	if _, err := resolveOMTModel(root, "selected"); !errors.Is(err, omtModelsNoChoice) {
		t.Fatalf("clear left a selection: %v", err)
	}
	if got := contacts.Load(); got != 0 {
		t.Fatalf("local actions contacted model provider %d times", got)
	}
}

func omtModelsAction(t *testing.T, page Page, label string) Request {
	t.Helper()
	for _, action := range page.Actions {
		if action.Label == label {
			if (action.Op == "save" || action.Op == "clear") && action.Confirm == "" {
				t.Fatalf("%q did not ask for confirmation", label)
			}
			return Request{Op: action.Op, Key: action.Key}
		}
	}
	t.Fatalf("missing action %q on page %q", label, page.Text)
	return Request{}
}
