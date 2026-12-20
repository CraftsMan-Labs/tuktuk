package tui

import (
	"slices"
	"strings"

	"tuktuk/internal/model"
)

// The catalog is a display cache, not a grant. Every send still uses the
// normal preview and binding checks against the server's current policy.
type catalog struct {
	choices []modelOption
	order   []int
	recent  []modelKey
	loaded  bool
}

type modelOption struct {
	destination
	search string
}

type modelKey struct{ account, name, binding string }

func (d destination) modelKey() modelKey { return modelKey{d.account, d.name, d.binding} }

func (c *catalog) find(k modelKey) int {
	if k.binding == "" {
		return -1
	}
	return slices.IndexFunc(c.choices, func(d modelOption) bool { return d.modelKey() == k })
}

func (a *console) cachedDestination(account, name, binding string) (destination, bool) {
	c := &a.chat.catalog
	if i := c.find(modelKey{account, name, binding}); i >= 0 {
		return c.choices[i].destination, true
	}
	return destination{}, false
}

func (c *catalog) replace(accounts []model.Account) {
	clear(c.choices)
	c.choices = c.choices[:0]
	c.addAccounts(accounts)
}

func (c *catalog) addAccounts(accounts []model.Account) {
	c.order = c.order[:0]
	c.loaded = true
	add := func(d destination) {
		c.choices = append(c.choices, modelOption{d, strings.ToLower(d.account + " " + d.mode + " " + d.name + " " + d.label)})
	}
	for _, acct := range accounts {
		if acct.Status != "ready" || !model.ValidBinding(acct.Binding) || billingMode(acct.Mode) == "" {
			status := acct.Status
			if status == "ready" {
				status = "unavailable"
			}
			add(destination{account: acct.Account, name: status, mode: acct.Mode})
			continue
		}
		for _, name := range acct.Models {
			d := destination{
				account: acct.Account, name: name, binding: acct.Binding, mode: acct.Mode,
				identity: acct.Identity, url: acct.URL, label: acct.Labels[name], localFind: acct.LocalFind,
				fileSharing: acct.FileSharing[name],
			}
			if grant, ok := acct.Workspaces[name]; ok && acct.Mode == "local" {
				d.grant = &grant
			}
			add(d)
		}
	}
}

func (c *catalog) forgetAccount(account string) {
	c.order = c.order[:0]
	count := len(c.choices)
	c.choices = slices.DeleteFunc(c.choices, func(d modelOption) bool { return d.account == account })
	c.recent = slices.DeleteFunc(c.recent, func(k modelKey) bool { return k.account == account })
	if count != 0 && len(c.choices) == 0 {
		c.loaded = false
	}
}

func (c *catalog) remember(d destination) {
	const maxRecent = 5
	k := d.modelKey()
	i := slices.Index(c.recent, k)
	if i == 0 {
		return
	}
	if i < 0 {
		if len(c.recent) < maxRecent {
			c.recent = append(c.recent, modelKey{})
		}
		i = len(c.recent) - 1
	}
	copy(c.recent[1:i+1], c.recent[:i])
	c.recent[0] = k
	c.order = c.order[:0]
}

func (c *catalog) orderChoices() {
	if len(c.order) != 0 {
		return
	}
	kept := c.recent[:0]
	for _, k := range c.recent {
		if i := c.find(k); i >= 0 {
			kept = append(kept, k)
			c.order = append(c.order, i)
		}
	}
	clear(c.recent[len(kept):])
	c.recent = kept
	recent := c.order
	for i, d := range c.choices {
		if d.binding != "" && !slices.Contains(recent, i) {
			c.order = append(c.order, i)
		}
	}
	for i, d := range c.choices {
		if d.binding == "" {
			c.order = append(c.order, i)
		}
	}
}
