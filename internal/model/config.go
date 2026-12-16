package model

import (
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"tuktuk/internal/home"
	"tuktuk/internal/plan"
)

const (
	configName = "models.json"
	secretName = ".model-binding-key"
	openAIBase = "https://api.openai.com/v1"
)

var (
	localPath    = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)*/?$`)
	bindingKeyMu sync.Mutex
)

type config struct {
	Profile  string           `json:"profile"`
	Accounts map[string]grant `json:"accounts"`
}

type grant struct {
	Mode   string   `json:"mode"`
	URL    string   `json:"url"`
	Key    string   `json:"key"`
	Models []string `json:"models"`
}

func load(root *os.Root) (*config, error) {
	raw, err := home.ReadPrivateConfig(root, configName)
	if errors.Is(err, fs.ErrNotExist) {
		return &config{Profile: "local"}, nil
	}
	var c *config
	if err != nil || json.Unmarshal(raw, &c, json.RejectUnknownMembers(true)) != nil || c == nil {
		return nil, ErrConfig
	}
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
			if g.Key != "" || !validLocalURL(g.URL) {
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
		c.Accounts[name] = g
	}
	return c, nil
}

func validLocalURL(raw string) bool {
	if len(raw) > 2048 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || raw != u.Scheme+"://"+u.Host+u.Path ||
		!localPath.MatchString(u.Path) || (len(u.Path) > 1 && path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/")) {
		return false
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || !ip.IsLoopback() || ip.Zone() != "" || (ip.Is6() && !strings.HasPrefix(u.Host, "[")) || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if p := u.Port(); p != "" {
		port, err := strconv.ParseUint(p, 10, 16)
		return err == nil && port != 0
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
	if g.Mode != "local" && c.Profile != "connected" {
		return grant{}, ErrDisabled
	}
	return g, nil
}

func (g grant) allows(name string) bool {
	_, ok := slices.BinarySearch(g.Models, name)
	return ok
}

func (g grant) same(other grant) bool {
	return g.Mode == other.Mode && g.URL == other.URL && g.Key == other.Key && slices.Equal(g.Models, other.Models)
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
