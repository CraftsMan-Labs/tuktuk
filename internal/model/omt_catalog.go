package model

import (
	"cmp"
	"os"
	"slices"
)

// ConfiguredModelAccount is an allowlist preview, not proof of provider
// availability, sign-in, or an approval binding.
type ConfiguredModelAccount struct {
	Account, Mode string
	Models        []string
}

// ConfiguredModelCatalog returns the model allowlists permitted by current
// policy. It never resolves credentials, contacts a provider, or writes state.
func ConfiguredModelCatalog(root *os.Root) ([]ConfiguredModelAccount, error) {
	c, err := load(root)
	if err != nil {
		return nil, err
	}
	p := c.policy()
	out := make([]ConfiguredModelAccount, 0, len(c.Accounts))
	for account, g := range c.Accounts {
		if p.checkGrant(g) == nil {
			out = append(out, ConfiguredModelAccount{account, g.Mode, g.Models})
		}
	}
	slices.SortFunc(out, func(a, b ConfiguredModelAccount) int { return cmp.Compare(a.Account, b.Account) })
	return out, nil
}
