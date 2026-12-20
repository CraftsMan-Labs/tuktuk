package tui

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"tuktuk/internal/model"
	"tuktuk/internal/plan"
)

type providerForm struct {
	Account string   `json:"account"`
	Mode    string   `json:"mode"`
	URL     string   `json:"url"`
	Models  []string `json:"models"`
	step    int
	choice  int
}

var protocols = [...]struct{ mode, label string }{
	{"custom", "OpenAI Chat Completions"},
	{"custom-responses", "OpenAI Responses"},
	{"anthropic", "Anthropic Messages"},
}

const (
	protocolStep = iota
	accountStep
	baseStep
	modelsStep
	providerReview
	keyStep
)

func (a *console) openProvider() {
	a.overlay("provider")
	a.provider = providerForm{}
	a.providerPage()
}

func (a *console) providerPage() {
	p := &a.provider
	a.scroll, a.input, a.notice = 0, "", ""
	switch p.step {
	case protocolStep:
		a.lines = []string{"Choose the provider protocol"}
		for i, protocol := range protocols {
			prefix := "  "
			if i == p.choice {
				prefix = "> "
			}
			a.lines = append(a.lines, prefix+protocol.label)
		}
	case accountStep:
		a.lines = []string{protocols[p.choice].label, "", "Choose a unique account name (1-64 letters, digits, - or _)."}
		a.input = p.Account
	case baseStep:
		a.lines = []string{"Enter the provider base URL including any version prefix.", "Use HTTPS or a loopback IP. No key, query or fragment.", "TukTuk appends " + model.Endpoint(p.Mode, "")}
		a.input = p.URL
	case modelsStep:
		a.lines = []string{"Enter exact model IDs separated by commas or spaces.", "Example: org/model-a, org/model-b", "Only these IDs will be available."}
		a.input = strings.Join(p.Models, ", ")
	case providerReview:
		a.lines = []string{"Review API provider", protocols[p.choice].label, "Account: " + p.Account, "POST " + model.Endpoint(p.Mode, p.URL), "Models: " + strings.Join(p.Models, ", "), "",
			"Approved requests send your API key and prompt to this provider. Provider charges may apply.",
			"The key is stored in plaintext in private models.json. First setup enables connected access. Connect ChatGPT first if you need both.",
			"Saving refreshes the catalog and may contact other configured providers."}
	case keyStep:
		a.lines = []string{"API key for " + p.Account, model.Endpoint(p.Mode, p.URL), "", "Enter the provider key, not the TukTuk login code. Enter saves and refreshes."}
	}
	a.rebuild()
}

func (a *console) providerKey(k key) {
	if a.busy() {
		return
	}
	p := &a.provider
	switch k.name {
	case "esc":
		a.input, a.provider = "", providerForm{}
		a.openChat()
		return
	case "backtab":
		if p.step > 0 {
			p.step--
			a.providerPage()
		}
		return
	case "pgup", "pgdn":
		a.move(k.name)
		return
	}
	if p.step == protocolStep && (k.name == "up" || k.name == "down") {
		p.choice = cycle(p.choice, len(protocols), k.name)
		a.providerPage()
		return
	}
	if p.step == providerReview {
		if !a.typedApproval(k, "save") {
			return
		}
	} else if k.name != "enter" {
		if p.step != protocolStep {
			a.edit(k)
			if p.step == keyStep && (k.name == "oversize" || k.text != "" && a.notice != "") {
				a.input = ""
			}
		}
		return
	}
	switch p.step {
	case protocolStep:
		p.Mode = protocols[p.choice].mode
	case accountStep:
		if !plan.ValidID(a.input) {
			a.notice = "Invalid account name"
			return
		}
		p.Account = a.input
	case baseStep:
		base := strings.TrimSpace(a.input)
		if !model.ValidCustomBase(base) {
			a.notice = "Invalid base. Use HTTPS or loopback IP."
			return
		}
		p.URL = strings.TrimSuffix(base, "/")
	case modelsStep:
		names := strings.Fields(strings.ReplaceAll(a.input, ",", " "))
		seen := make(map[string]bool, len(names))
		for _, name := range names {
			if !plan.ValidModelName(name) || seen[name] {
				a.notice = "Invalid or duplicate model ID"
				return
			}
			seen[name] = true
		}
		if len(names) == 0 {
			a.notice = "Enter at least one model ID"
			return
		}
		p.Models = names
	case keyStep:
		key := strings.TrimSuffix(strings.TrimSuffix(a.input, "\n"), "\r")
		a.input = ""
		if key == "" || key == a.api.secret || len(key) > 16<<10 || strings.IndexFunc(key, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
			a.notice = "Invalid provider key"
			return
		}
		body := []byte(encoded(struct {
			providerForm
			Key string `json:"key"`
		}{*p, key}))
		a.load(query{kind: "provider", command: &action{body: body}})
		return
	}
	p.step++
	a.providerPage()
}

func (s api) saveProvider(ctx context.Context, body []byte) error {
	res, err := s.open(ctx, "models/custom", body, false)
	if err == nil {
		defer res.Body.Close()
		switch res.StatusCode {
		case http.StatusNoContent:
			return nil
		case 400:
			return errors.New("Check URL, model IDs and key")
		case 403:
			return errors.New("Provider blocked by profile")
		case 409:
			return errors.New("Duplicate name or invalid models.json")
		case 413:
			return errors.New("Config exceeds 64 KiB")
		}
	}
	return errors.New("Save unconfirmed. Check /model first.")
}

func (a *console) providerResult(err error) {
	if err != nil {
		a.notice = err.Error()
		return
	}
	a.provider = providerForm{}
	a.openChat()
	a.chat.loaded = false
	a.openModels()
}
