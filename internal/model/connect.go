package model

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"slices"

	"tuktuk/internal/deployment"
	"tuktuk/internal/home"
	"tuktuk/internal/plan"
	"tuktuk/internal/siwc"
)

const firstAccount = "personal"

// LoginOptions is local metadata only. Opening the account picker must not
// contact a provider, refresh credentials or enable a disabled account.
type LoginOptions struct {
	Accounts []string `json:"accounts"`
	Setup    bool     `json:"setup"`
}

func canEnroll(root *os.Root) bool {
	profile, err := deployment.Current()
	if err != nil || profile != deployment.Legacy && profile != deployment.Connected {
		return false
	}
	_, err = root.Lstat(configName)
	return errors.Is(err, fs.ErrNotExist)
}

func SignInOptions(root *os.Root) (LoginOptions, error) {
	if canEnroll(root) {
		return LoginOptions{Accounts: []string{firstAccount}, Setup: true}, nil
	}
	c, err := load(root)
	if err != nil {
		return LoginOptions{}, err
	}
	var options LoginOptions
	for name, g := range c.Accounts {
		if g.Mode == "chatgpt" && c.policy().checkGrant(g) == nil {
			options.Accounts = append(options.Accounts, name)
		}
	}
	slices.Sort(options.Accounts)
	return options, nil
}

// Connect authenticates only the requested account. An existing grant can
// never turn into first-use enrollment if configuration changes mid-dialog.
func Connect(ctx context.Context, root *os.Root, account string, setup bool, present func(string) error) (Account, error) {
	if setup {
		allowed := func() bool { return account == firstAccount && canEnroll(root) }
		if !allowed() {
			return Account{}, ErrDisabled
		}
		if err := siwc.SignIn(ctx, root, account, allowed, present); err != nil {
			return Account{}, err
		}
		return providers.enroll(ctx, root, allowed)
	}
	p, g, err := chatGPTGrant(root, account)
	if err != nil {
		return Account{}, err
	}
	if err := siwc.SignIn(ctx, root, account, policyGuard(root, p, account, g), present); err != nil {
		return Account{}, err
	}
	a, _, err := providers.resolve(ctx, root, p, account, g)
	if err == nil {
		a.setFindSharing(p, g)
	}
	return a, err
}

func (s service) enroll(ctx context.Context, root *os.Root, allowed func() bool) (Account, error) {
	bearer, identity, err := s.token(ctx, root, firstAccount, allowed)
	if err != nil || !validBearer(bearer) || identity == "" || !allowed() {
		return Account{}, ErrAuth
	}
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	// Capture only today's visible, valid IDs. Future models require an
	// explicit grant, and the normal adapter still rechecks every dispatch.
	g := grant{Mode: "chatgpt", URL: openAIBase}
	names, labels, err := s.readCatalog(ctx, g, bearer, plan.ValidModelName)
	if err != nil || len(names) == 0 {
		return Account{}, ErrUnavailable
	}
	data, err := json.Marshal(map[string]any{"profile": "connected", "accounts": map[string]any{
		firstAccount: map[string]any{"mode": "chatgpt", "models": names},
	}})
	// Serialize only local publication, not the browser or catalog requests.
	configWriteMu.Lock()
	defer configWriteMu.Unlock()
	if err != nil || len(data) > 64<<10 || ctx.Err() != nil || !allowed() {
		return Account{}, ErrConfig
	}
	if err := home.Create(root, configName, data); err != nil {
		return Account{}, ErrConfig
	}
	p, current, err := chatGPTGrant(root, firstAccount)
	if err != nil {
		return Account{}, err
	}
	g.Models = slices.Sorted(slices.Values(names))
	if !current.same(g) {
		return Account{}, ErrBinding
	}
	a := Account{Account: firstAccount, Mode: g.Mode, URL: g.URL, Identity: identity, Models: names, Labels: labels, Status: "ready"}
	a.setFindSharing(p, current)
	a.Binding = bind(p, current, a)
	return a, nil
}
