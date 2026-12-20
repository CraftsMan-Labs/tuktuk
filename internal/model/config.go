package model

import (
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"tuktuk/internal/deployment"
	"tuktuk/internal/home"
	"tuktuk/internal/plan"
	"tuktuk/internal/workspace"
)

const (
	configName      = "models.json"
	secretName      = ".model-binding-key"
	openAIBase      = "https://api.openai.com/v1"
	sharingAsk      = "ask"
	sharingSelected = "selected"
	sharingPrivate  = "private"
)

var (
	basePath     = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)*/?$`)
	hostLabel    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	bindingKeyMu sync.Mutex
)

// Serialize configuration writers within the process holding the home lock.
var configWriteMu sync.Mutex

type config struct {
	Profile    string           `json:"profile"`
	Accounts   map[string]grant `json:"accounts"`
	Governance governanceConfig `json:"governance,omitzero"`
	deployment deployment.Profile
}

type grant struct {
	Mode        string                     `json:"mode"`
	URL         string                     `json:"url"`
	Key         string                     `json:"key"`
	Models      []string                   `json:"models"`
	Inspection  inspectionPolicy           `json:"pii_patterns,omitzero"`
	Workspaces  map[string]workspace.Grant `json:"workspaces,omitempty"`
	FileSharing map[string]string          `json:"file_sharing,omitempty"`
	governance  modelGovernance
}

func load(root *os.Root) (*config, error) {
	profile, err := deployment.Current()
	if err != nil {
		return nil, err
	}
	raw, err := home.ReadPrivateConfig(root, configName)
	if errors.Is(err, fs.ErrNotExist) {
		return &config{Profile: "local", deployment: profile}, nil
	}
	if err != nil {
		return nil, ErrConfig
	}
	return parseConfig(raw, profile)
}

func parseConfig(raw []byte, profile deployment.Profile) (*config, error) {
	var c *config
	if json.Unmarshal(raw, &c, json.RejectUnknownMembers(true)) != nil || c == nil {
		return nil, ErrConfig
	}
	c.deployment = profile
	if c.Profile == "" {
		c.Profile = "local"
	}
	if c.Profile != "local" && c.Profile != "connected" {
		return nil, ErrConfig
	}
	for name, g := range c.Accounts {
		if !plan.ValidID(name) || len(g.Models) == 0 {
			return nil, ErrConfig
		}
		switch g.Mode {
		case "local":
			if g.Key != "" || !validBaseURL(g.URL, true) {
				return nil, ErrConfig
			}
			g.URL = strings.TrimSuffix(g.URL, "/")
		case "custom", "custom-responses", "anthropic":
			if !validBearer(g.Key) || !validBaseURL(g.URL, false) {
				return nil, ErrConfig
			}
			g.URL = strings.TrimSuffix(g.URL, "/")
		case "api", "chatgpt":
			if g.URL != "" || (g.Mode == "api" && !validBearer(g.Key)) || (g.Mode == "chatgpt" && g.Key != "") {
				return nil, ErrConfig
			}
			g.URL = openAIBase
		default:
			return nil, ErrConfig
		}
		slices.Sort(g.Models)
		for i, m := range g.Models {
			if !plan.ValidModelName(m) || (i != 0 && g.Models[i-1] == m) {
				return nil, ErrConfig
			}
		}
		for model, w := range g.Workspaces {
			if g.Mode != "local" || !g.allows(model) || !w.Valid() {
				return nil, ErrConfig
			}
			slices.Sort(w.Files)
			slices.Sort(w.Tools)
		}
		for model, mode := range g.FileSharing {
			if !g.allows(model) || mode != sharingAsk && mode != sharingSelected && mode != sharingPrivate {
				return nil, ErrConfig
			}
		}
		c.Accounts[name] = g
	}
	if !c.installGovernance() {
		return nil, ErrConfig
	}
	return c, nil
}

// Plain HTTP is safe only for a literal loopback address. Never allow
// credentials, query parameters, fragments or ambiguous paths in public URLs.
func validBaseURL(raw string, localOnly bool) bool {
	if len(raw) > 2048 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || raw != u.Scheme+"://"+u.Host+u.Path ||
		!basePath.MatchString(u.Path) || (len(u.Path) > 1 && path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/")) {
		return false
	}
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	if p := u.Port(); p != "" {
		port, err := strconv.ParseUint(p, 10, 16)
		if err != nil || port == 0 {
			return false
		}
	}
	host := u.Hostname()
	loopback := localOnly || u.Scheme == "http"
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == "" && (!loopback || ip.IsLoopback()) && ip.Is6() == strings.HasPrefix(u.Host, "[")
	}
	if loopback || len(host) > 253 || strings.HasPrefix(u.Host, "[") {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if !hostLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func validBearer(s string) bool {
	if s == "" || len(s) > 16<<10 {
		return false
	}
	for i := range len(s) {
		if s[i] < '!' || s[i] > '~' {
			return false
		}
	}
	return true
}

func (c *config) allowed(account string) (grant, error) {
	g, ok := c.Accounts[account]
	if !ok {
		return grant{}, ErrNotFound
	}
	if err := c.policy().checkGrant(g); err != nil {
		return grant{}, err
	}
	return g, nil
}

type accountPolicy struct {
	deployment deployment.Profile
	configured string
}

func (c *config) policy() accountPolicy {
	return accountPolicy{deployment: c.deployment, configured: c.Profile}
}

func (p accountPolicy) allowsPathSearch() bool {
	return p.deployment == deployment.Legacy || p.deployment == deployment.Connected
}

func (p accountPolicy) checkGrant(g grant) error {
	switch p.deployment {
	case deployment.Legacy, deployment.Connected:
		if g.Mode != "local" && p.configured != "connected" {
			return ErrDisabled
		}
	case deployment.Restricted:
		if g.Mode != "local" {
			return ErrDisabled
		}
		if len(g.Inspection) == 0 {
			return ErrInspectionRequired
		}
	default: // Air-gapped, or an unknown ceiling.
		return ErrDisabled
	}
	return nil
}

func (p accountPolicy) same(other accountPolicy, g grant) bool {
	return p.deployment == other.deployment &&
		(g.Mode == "local" && len(g.Workspaces) == 0 || p.configured == other.configured)
}

func (g grant) allows(name string) bool {
	_, ok := slices.BinarySearch(g.Models, name)
	return ok
}

func (g grant) sharing(name string) string {
	if mode, ok := g.FileSharing[name]; ok {
		return mode
	}
	return sharingAsk
}

func (g grant) same(other grant) bool {
	return g.Mode == other.Mode && g.URL == other.URL && g.Key == other.Key &&
		slices.Equal(g.Models, other.Models) && g.Inspection.same(other.Inspection) &&
		maps.Equal(g.FileSharing, other.FileSharing) &&
		maps.EqualFunc(g.Workspaces, other.Workspaces, sameWorkspace) && g.governance.same(other.governance)
}

func sameWorkspace(a, b workspace.Grant) bool {
	if a.ID != b.ID || !slices.Equal(a.Files, b.Files) || !slices.Equal(a.Tools, b.Tools) {
		return false
	}
	if a.Check == nil || b.Check == nil {
		return a.Check == b.Check
	}
	return a.Check.Path == b.Check.Path && a.Check.SHA256 == b.Check.SHA256 &&
		slices.Equal(a.Check.Args, b.Check.Args)
}

// Initialize the fingerprint key atomically. The server already holds the
// cross-process home lock; concurrent discoveries only need this mutex.
func bindingKey(root *os.Root) ([]byte, error) {
	key, err := home.ReadPrivateConfig(root, secretName)
	if errors.Is(err, fs.ErrNotExist) {
		bindingKeyMu.Lock()
		defer bindingKeyMu.Unlock()
		key, err = home.ReadPrivateConfig(root, secretName)
		if errors.Is(err, fs.ErrNotExist) {
			key = make([]byte, 32)
			rand.Read(key)
			err = home.Atomic(root, secretName, key)
		}
	}
	if err != nil || len(key) != 32 {
		return nil, ErrUnavailable
	}
	return key, nil
}
