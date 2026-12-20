package builtin

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"tuktuk/internal/home"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
)

const (
	omtModelsConfigFile    = "omt-models.json"
	omtModelsSelectionFile = "omt-model-selection.json"
	omtModelsInitial       = "none"
	omtModelsPageSize      = 12
)

var modelsPlugin = Plugin{
	ID:          "omt-models",
	Title:       "Model roles and presets",
	Permission:  "omt:models",
	Description: "Inspect model grants and save an exact destination and reasoning preference for the Agent workspace.",
	Open:        openOMTModels,
	SetEnabled:  setOMTModelsEnabled,
}

var omtModels = struct {
	sync.Mutex
	enabled map[*os.Root]bool
}{enabled: make(map[*os.Root]bool)}

var (
	omtModelsBadConfig = errors.New("omt-models.json is invalid or not private; check its version, roles, presets and reasoning levels")
	omtModelsBadState  = errors.New("cannot access the private model selection")
	omtModelsStale     = errors.New("model selection or grant changed; review the destination again")
	omtModelsNoChoice  = errors.New("no workspace model selection is saved")
)

type omtModelSelection struct {
	Account   string `json:"account"`
	Model     string `json:"model"`
	Mode      string `json:"mode"`
	Reasoning string `json:"reasoning"`
}

func (s omtModelSelection) destination() string {
	return s.Account + " / " + s.Model + " (" + s.Mode + ")"
}

func (s omtModelSelection) valid() bool {
	if !plan.ValidID(s.Account) || !plan.ValidModelName(s.Model) || !omtValidReasoning(s.Reasoning) {
		return false
	}
	switch s.Mode {
	case "local", "api", "chatgpt", "custom", "custom-responses", "anthropic":
		return true
	}
	return false
}

func omtValidReasoning(value string) bool {
	switch value {
	case "default", "none", "minimal", "low", "medium", "high", "xhigh":
		return true
	}
	return false
}

type omtModelsConfig struct {
	Version   int                            `json:"version"`
	Roles     map[string]string              `json:"roles,omitempty"`
	Presets   map[string]omtModelSelection   `json:"presets,omitempty"`
	Reasoning map[string]map[string][]string `json:"reasoning,omitempty"`
}

func (c omtModelsConfig) allowsReasoning(s omtModelSelection) bool {
	return s.Reasoning == "default" || slices.Contains(c.Reasoning[s.Account][s.Model], s.Reasoning)
}

func readOMTModelsConfig(root *os.Root) (omtModelsConfig, error) {
	var c omtModelsConfig
	raw, err := home.ReadPrivateConfig(root, omtModelsConfigFile)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil || json.Unmarshal(raw, &c, json.RejectUnknownMembers(true)) != nil || c.Version != 1 ||
		len(c.Roles) > 24 || len(c.Presets) > 24 || len(c.Reasoning) > 64 {
		return c, omtModelsBadConfig
	}
	for account, models := range c.Reasoning {
		if !plan.ValidID(account) || len(models) == 0 || len(models) > 64 {
			return c, omtModelsBadConfig
		}
		for name, levels := range models {
			if !plan.ValidModelName(name) || len(levels) == 0 || len(levels) > 6 {
				return c, omtModelsBadConfig
			}
			for i, level := range levels {
				if level == "default" || !omtValidReasoning(level) || slices.Contains(levels[:i], level) {
					return c, omtModelsBadConfig
				}
			}
		}
	}
	for name, preset := range c.Presets {
		if !plan.ValidID(name) || !preset.valid() || !c.allowsReasoning(preset) {
			return c, omtModelsBadConfig
		}
	}
	for name, preset := range c.Roles {
		if _, ok := c.Presets[preset]; !plan.ValidID(name) || !ok {
			return c, omtModelsBadConfig
		}
	}
	return c, nil
}

type omtModelState struct {
	Version   int                `json:"version"`
	Revision  string             `json:"revision"`
	Selection *omtModelSelection `json:"selection"`
}

func readOMTModelState(root *os.Root) (omtModelState, error) {
	var s omtModelState
	raw, err := home.ReadPrivateConfig(root, omtModelsSelectionFile)
	if errors.Is(err, fs.ErrNotExist) {
		return omtModelState{Version: 1, Revision: omtModelsInitial}, nil
	}
	if err != nil || len(raw) > 1024 || json.Unmarshal(raw, &s, json.RejectUnknownMembers(true)) != nil || s.Version != 1 ||
		len(s.Revision) != 32 || strings.IndexFunc(s.Revision, func(r rune) bool { return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') }) >= 0 ||
		s.Selection != nil && !s.Selection.valid() {
		return s, omtModelsBadState
	}
	return s, nil
}

func setOMTModelsEnabled(host Host, enabled bool) {
	omtModels.Lock()
	defer omtModels.Unlock()
	if enabled {
		omtModels.enabled[host.Root] = true
	} else {
		delete(omtModels.enabled, host.Root)
	}
}

type omtModelView struct {
	config  omtModelsConfig
	state   omtModelState
	catalog []model.ConfiguredModelAccount
}

func readOMTModelView(root *os.Root) (omtModelView, error) {
	var v omtModelView
	var err error
	if v.config, err = readOMTModelsConfig(root); err != nil {
		return v, err
	}
	if v.state, err = readOMTModelState(root); err != nil {
		return v, err
	}
	v.catalog, err = model.ConfiguredModelCatalog(root)
	return v, err
}

func (v omtModelView) grant(account, name string) (string, error) {
	i, ok := slices.BinarySearchFunc(v.catalog, account, func(a model.ConfiguredModelAccount, b string) int {
		return cmp.Compare(a.Account, b)
	})
	if ok {
		g := &v.catalog[i]
		if _, ok := slices.BinarySearch(g.Models, name); ok {
			return g.Mode, nil
		}
	}
	return "", model.ErrNotAllowed
}

func (v omtModelView) resolve(selector string) (omtModelSelection, error) {
	var s omtModelSelection
	kind, id, _ := strings.Cut(selector, ":")
	switch kind {
	case "selected":
		if selector != "selected" {
			return s, ErrInvalid
		}
		if v.state.Selection == nil {
			return s, omtModelsNoChoice
		}
		s = *v.state.Selection
	case "role", "preset":
		if !plan.ValidID(id) {
			return s, ErrInvalid
		}
		if kind == "role" {
			id = v.config.Roles[id]
		}
		var ok bool
		s, ok = v.config.Presets[id]
		if !ok {
			return s, errors.New("model role or preset is not configured")
		}
	case "model":
		account, name, ok := strings.Cut(id, ":")
		if !ok || !plan.ValidID(account) || !plan.ValidModelName(name) {
			return s, ErrInvalid
		}
		mode, err := v.grant(account, name)
		return omtModelSelection{Account: account, Model: name, Mode: mode, Reasoning: "default"}, err
	default:
		return s, ErrInvalid
	}
	mode, err := v.grant(s.Account, s.Model)
	if err != nil || s.Mode != mode || !v.config.allowsReasoning(s) {
		return omtModelSelection{}, omtModelsStale
	}
	return s, nil
}

// resolveOMTModel is for an explicit workspace selection, never a fallback.
// The native review still resolves availability and binds the exact identity.
func resolveOMTModel(root *os.Root, selector string) (omtModelSelection, error) {
	if selector != "selected" && !strings.HasPrefix(selector, "role:") && !strings.HasPrefix(selector, "preset:") {
		return omtModelSelection{}, ErrInvalid
	}
	omtModels.Lock()
	defer omtModels.Unlock()
	if !omtModels.enabled[root] {
		return omtModelSelection{}, ErrDisabled
	}
	v, err := readOMTModelView(root)
	if err != nil {
		return omtModelSelection{}, err
	}
	return v.resolve(selector)
}

func openOMTModels(ctx context.Context, host Host, req Request) (Page, error) {
	if len(req.Key) > 512 || len(req.Input) > 128 || (req.Op != "search" && req.Input != "") {
		return Page{}, ErrInvalid
	}
	omtModels.Lock()
	defer omtModels.Unlock()
	if !omtModels.enabled[host.Root] {
		return Page{}, ErrDisabled
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	v, err := readOMTModelView(host.Root)
	if err != nil {
		return Page{}, err
	}
	switch req.Op {
	case "open", "roles", "presets":
		if req.Key != "" {
			return Page{}, ErrInvalid
		}
		if req.Op != "open" {
			return v.namedPage(req.Op), nil
		}
		return v.overview(""), nil
	case "catalog", "search":
		var query string
		var offset int
		if req.Op == "search" {
			if req.Key != "" {
				return Page{}, ErrInvalid
			}
			query = strings.TrimSpace(req.Input)
		} else if req.Key != "" {
			n, value, ok := strings.Cut(req.Key, "|")
			if offset, err = strconv.Atoi(n); !ok || err != nil || offset < 0 || offset > 64<<10 || offset%omtModelsPageSize != 0 {
				return Page{}, ErrInvalid
			}
			query = value
		}
		if len(query) > 128 || !utf8.ValidString(query) || strings.IndexFunc(query, unicode.IsControl) >= 0 {
			return Page{}, ErrInvalid
		}
		return v.catalogPage(query, offset), nil
	case "inspect":
		selection, err := v.resolve(req.Key)
		if err != nil {
			return Page{}, err
		}
		return v.selectionPage(req.Key, selection), nil
	case "save", "clear":
		var selection *omtModelSelection
		message := "Workspace model selection cleared."
		if req.Op == "save" {
			parts := strings.SplitN(req.Key, "|", 6)
			if len(parts) != 6 || parts[0] != v.state.Revision {
				return Page{}, omtModelsStale
			}
			current, err := v.resolve(parts[5])
			if err != nil || current.Account != parts[1] || current.Model != parts[2] || current.Mode != parts[3] {
				return Page{}, omtModelsStale
			}
			current.Reasoning = parts[4]
			if !current.valid() || !v.config.allowsReasoning(current) {
				return Page{}, omtModelsStale
			}
			selection = &current
			message = "Workspace model selection saved. No request was sent."
		} else if req.Key != v.state.Revision || v.state.Selection == nil {
			return Page{}, omtModelsStale
		}
		v.state = omtModelState{Version: 1, Revision: home.Token(16), Selection: selection}
		raw, err := json.Marshal(v.state)
		if err != nil {
			return Page{}, omtModelsBadState
		}
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		if err := home.Atomic(host.Root, omtModelsSelectionFile, raw); err != nil {
			return Page{}, omtModelsBadState
		}
		return v.overview(message), nil
	default:
		return Page{}, ErrInvalid
	}
}

func (v omtModelView) overview(message string) Page {
	var text strings.Builder
	text.WriteString("Model roles and presets\n\nBrowse exact account/model grants, inspect a preset or role, then explicitly save a workspace selection. This does not change chat, start a run, or contact providers. Native review still checks availability, sign-in and the exact destination. Reasoning is a saved preference only; it is not sent to providers.\n")
	if message != "" {
		text.WriteString("\n" + message + "\n")
	}
	page := Page{Actions: []Action{{Label: "Approved catalog", Op: "catalog"}, {Label: "Roles", Op: "roles"}, {Label: "Presets", Op: "presets"}}}
	if v.state.Selection == nil {
		text.WriteString("\nNo saved workspace selection.\n")
	} else {
		selection, err := v.resolve("selected")
		if err == nil {
			fmt.Fprintf(&text, "\nSaved selection: %s; reasoning preference: %s.\n", selection.destination(), selection.Reasoning)
			page.Actions = append(page.Actions, Action{Label: "Review saved selection", Op: "inspect", Key: "selected"})
		} else {
			fmt.Fprintf(&text, "\nSaved selection is unavailable: %s. It will not fall back.\n", v.state.Selection.destination())
		}
		page.Actions = append(page.Actions, Action{Label: "Clear saved selection", Op: "clear", Key: v.state.Revision, Confirm: "Remove the workspace selection? Chat and model grants are unchanged."})
	}
	text.WriteString(`
The catalog uses the private models.json allowlists and deployment policy. Create optional omt-models.json (0600) in the TukTuk home to add roles, presets and reasoning choices:
{"version":1,"roles":{"plan":"deep"},"presets":{"deep":{"account":"lab","model":"demo","mode":"local","reasoning":"high"}},"reasoning":{"lab":{"demo":["low","high"]}}}
Replace account, model and mode with exact catalog values. Each role names a preset. Set reasoning to "default" if no preference is needed; only list options intended for that exact account/model. The confirmed selection is stored privately in omt-model-selection.json.`)
	page.Text = text.String()
	return page
}

func (v omtModelView) namedPage(kind string) Page {
	page := Page{Actions: []Action{{Label: "Back to models", Op: "open"}}}
	var text strings.Builder
	ids := slices.Sorted(maps.Keys(v.config.Roles))
	prefix := "role:"
	if kind == "presets" {
		ids = slices.Sorted(maps.Keys(v.config.Presets))
		prefix = "preset:"
		text.WriteString("Model presets\n")
	} else {
		text.WriteString("Model roles\n")
	}
	if len(ids) == 0 {
		text.WriteString("None configured. See the models overview for the private configuration format.")
	}
	for _, id := range ids {
		key := prefix + id
		selection, err := v.resolve(key)
		if err != nil {
			fmt.Fprintf(&text, "\n%s — unavailable under current grants and options", id)
			continue
		}
		fmt.Fprintf(&text, "\n%s — %s; reasoning preference: %s", id, selection.destination(), selection.Reasoning)
		page.Actions = append(page.Actions, Action{Label: "Review " + id, Op: "inspect", Key: key})
	}
	page.Text = text.String()
	return page
}

func (v omtModelView) catalogPage(query string, offset int) Page {
	page := Page{Actions: []Action{{Label: "Back to models", Op: "open"}, {Label: "Search catalog", Op: "search", Prompt: "Account, model ID or provider mode (blank lists all)"}}}
	var text strings.Builder
	text.WriteString("Approved model catalog\n\nThese are configured grants, not verified provider availability.\n")
	needle := strings.ToLower(query)
	seen, shown := 0, 0
	more := false
catalog:
	for _, account := range v.catalog {
		matchAccount := strings.Contains(strings.ToLower(account.Account), needle) || strings.Contains(account.Mode, needle)
		for _, name := range account.Models {
			if !matchAccount && !strings.Contains(strings.ToLower(name), needle) {
				continue
			}
			seen++
			if seen <= offset {
				continue
			}
			if shown == omtModelsPageSize {
				more = true
				break catalog
			}
			shown++
			s := omtModelSelection{Account: account.Account, Model: name, Mode: account.Mode}
			fmt.Fprintln(&text, s.destination())
			page.Actions = append(page.Actions, Action{Label: "Review " + s.destination(), Op: "inspect", Key: "model:" + account.Account + ":" + name})
		}
	}
	if shown == 0 {
		text.WriteString("No matching approved model IDs on this page.\n")
	}
	if offset != 0 {
		page.Actions = append(page.Actions, Action{Label: "Previous page", Op: "catalog", Key: strconv.Itoa(offset-omtModelsPageSize) + "|" + query})
	}
	if more {
		page.Actions = append(page.Actions, Action{Label: "Next page", Op: "catalog", Key: strconv.Itoa(offset+omtModelsPageSize) + "|" + query})
	}
	page.Text = text.String()
	return page
}

func (v omtModelView) selectionPage(selector string, s omtModelSelection) Page {
	page := Page{
		Text:    fmt.Sprintf("Review workspace selection\n\nDestination: %s\nReasoning preference: %s\n\nThis saves an exact destination and a preference, not a grant or a provider option. It sends no request and forwards no chat history.", s.destination(), s.Reasoning),
		Actions: []Action{{Label: "Back to models", Op: "open"}},
	}
	add := func(level string) {
		key := strings.Join([]string{v.state.Revision, s.Account, s.Model, s.Mode, level, selector}, "|")
		page.Actions = append(page.Actions, Action{Label: "Save with " + level + " reasoning preference", Op: "save", Key: key, Confirm: "Save " + s.destination() + " with reasoning preference " + level + "? This will not send a request."})
	}
	add(s.Reasoning)
	if s.Reasoning != "default" {
		add("default")
	}
	for _, level := range v.config.Reasoning[s.Account][s.Model] {
		if level != s.Reasoning {
			add(level)
		}
	}
	return page
}
