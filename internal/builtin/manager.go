package builtin

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"maps"
	"regexp"
	"sync"

	"tuktuk/internal/home"
)

const grantsFile = "builtin-plugins.json"

var catalog []Plugin

func init() {
	catalog = []Plugin{
		usagePlugin, gitPlugin, filesPlugin, agentsPlugin, memoryPlugin, mcpPlugin,
		workspacePlugin, sessionsPlugin, contextPlugin, modelsPlugin, plannerPlugin,
		advisorPlugin, terminalPlugin, lspPlugin, debugPlugin, evalPlugin, skillsPlugin,
		rulesPlugin, browserPlugin, searchPlugin, forgePlugin, mediaPlugin, vibePlugin,
		researchPlugin, collabPlugin, marketplacePlugin,
	}
}

var operation = regexp.MustCompile(`^[a-z][a-z-]{0,31}$`)

var (
	ErrDisabled = errors.New("plugin disabled; review permissions again")
	ErrInvalid  = errors.New("invalid plugin request")
)

type Info struct {
	Plugin
	Enabled   bool `json:"enabled"`
	Installed bool `json:"installed"`
}

type Manager struct {
	host Host
	mu   sync.RWMutex
	// Pin the permission, not just the ID. A build requesting different
	// capabilities must be enabled again by the operator.
	grants map[string]string
}

func NewManager(host Host) (*Manager, error) {
	m := &Manager{host: host, grants: make(map[string]string)}
	data, err := home.ReadPrivateConfig(host.Root, grantsFile)
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	}
	if err != nil || json.Unmarshal(data, &m.grants) != nil || m.grants == nil {
		return nil, errors.New("invalid or unreadable " + grantsFile)
	}
	for _, p := range catalog {
		if p.SetEnabled != nil && m.grants[p.ID] == p.Permission {
			p.SetEnabled(host, true)
		}
	}
	return m, nil
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range catalog {
		if p.SetEnabled != nil && m.grants[p.ID] == p.Permission {
			p.SetEnabled(m.host, false)
		}
	}
	m.grants = nil
}

func (m *Manager) List() []Info {
	m.mu.RLock()
	defer m.mu.RUnlock()
	items := make([]Info, len(catalog))
	for i, p := range catalog {
		items[i] = Info{Plugin: p, Enabled: m.grants[p.ID] == p.Permission, Installed: installed(m.grants, p.ID)}
	}
	return items
}

func find(id string) (Plugin, bool) {
	for _, p := range catalog {
		if id == p.ID {
			return p, true
		}
	}
	return Plugin{}, false
}

func (m *Manager) Set(id, permission string, enabled bool) error {
	p, ok := find(id)
	if !ok || p.Permission != permission {
		return ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.grants == nil {
		return ErrDisabled
	}
	if !installed(m.grants, id) {
		return ErrInvalid
	}
	if (m.grants[id] == permission) == enabled {
		return nil
	}
	grants := maps.Clone(m.grants)
	if enabled {
		grants[id] = permission
	} else {
		grants[id] = ""
	}
	if err := m.save(grants); err != nil {
		return err
	}
	if p.SetEnabled != nil {
		p.SetEnabled(m.host, enabled)
	}
	return nil
}

func (m *Manager) Run(ctx context.Context, id string, req Request) (Page, error) {
	p, ok := find(id)
	if !ok || !operation.MatchString(req.Op) || len(req.Key) > 2048 || len(req.Input) > 16<<10 {
		return Page{}, ErrInvalid
	}
	// Revocation blocks new work. Don't hold the grants lock across I/O:
	// an external request already dispatched cannot be recalled.
	m.mu.RLock()
	enabled := m.grants[id] == p.Permission
	m.mu.RUnlock()
	if !enabled {
		return Page{}, ErrDisabled
	}
	return p.Open(ctx, m.host, req)
}
