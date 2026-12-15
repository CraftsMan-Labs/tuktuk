// Package extensions accepts data-only inspector cards. No extension code runs.
package extensions

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"

	"tuktuk/internal/home"
	"tuktuk/internal/plan"
)

const fileLimit = 64 << 10
const registryPath = "plugins/enabled.json"

type grant struct {
	ID          string   `json:"id"`
	Permissions []string `json:"permissions"`
}
type registry struct {
	Version int     `json:"version"`
	Plugins []grant `json:"plugins"`
}
type manifest struct {
	Version int `json:"version"`
	grant
}
type card struct {
	Slot  string  `json:"slot"`
	Title string  `json:"title"`
	Text  *string `json:"text"`
}
type Widget struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Text  string `json:"text"`
}
type snapshot struct {
	widget       Widget
	manifest, ui []byte
}
type Manager struct {
	root    *os.Root
	mu      sync.Mutex
	active  map[string]snapshot
	widgets []Widget
	changed chan struct{}
}

func Open(root *os.Root) (*Manager, error) {
	for _, dir := range []string{"imports", "plugins"} {
		if err := home.Dir(root, dir); err != nil {
			return nil, err
		}
	}
	m := &Manager{root: root, changed: make(chan struct{})}
	if err := m.Reload(); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) registry() (registry, error) {
	data, err := home.Read(m.root, registryPath, fileLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return registry{1, []grant{}}, nil
	}
	if err != nil {
		return registry{}, err
	}
	var r registry
	if json.Unmarshal(data, &r, json.RejectUnknownMembers(true)) != nil || r.Version != 1 || r.Plugins == nil {
		return registry{}, errors.New("invalid plugin registry")
	}
	seen := map[string]bool{}
	for _, g := range r.Plugins {
		if !plan.ValidID(g.ID) || seen[g.ID] || !slices.Equal(g.Permissions, []string{"ui:inspector"}) {
			return registry{}, errors.New("invalid plugin grant")
		}
		seen[g.ID] = true
	}
	return r, nil
}

func validate(id string, meta, ui []byte) (snapshot, error) {
	var spec manifest
	var c card
	if len(meta) > fileLimit || len(ui) > fileLimit || !plan.ValidID(id) || json.Unmarshal(meta, &spec, json.RejectUnknownMembers(true)) != nil || spec.ID != id || spec.Version != 1 || !slices.Equal(spec.Permissions, []string{"ui:inspector"}) {
		return snapshot{}, errors.New("invalid manifest or unauthorized permissions")
	}
	if json.Unmarshal(ui, &c, json.RejectUnknownMembers(true)) != nil || c.Slot != "app.inspector" || strings.TrimSpace(c.Title) == "" || c.Text == nil {
		return snapshot{}, errors.New("invalid inspector card")
	}
	return snapshot{Widget{id, c.Title, *c.Text}, meta, ui}, nil
}

func (m *Manager) read(dir, id string) (snapshot, error) {
	prefix := dir + "/" + id + "/"
	meta, err := home.Read(m.root, prefix+"manifest.json", fileLimit)
	if err != nil {
		return snapshot{}, err
	}
	ui, err := home.Read(m.root, prefix+"ui.json", fileLimit)
	if err != nil {
		return snapshot{}, err
	}
	if old, ok := m.active[id]; ok && bytes.Equal(old.manifest, meta) && bytes.Equal(old.ui, ui) {
		return old, nil
	}
	return validate(id, meta, ui)
}

func (m *Manager) Reload() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.registry()
	// A missing or invalid grant revokes access. Only a bad *card* edit may
	// retain an earlier registration, and only while its grant is still valid.
	m.refresh(r)
	return err
}

func (m *Manager) refresh(r registry) {
	active := make(map[string]snapshot, len(r.Plugins))
	widgets := make([]Widget, 0, len(r.Plugins))
	for _, g := range r.Plugins {
		s, err := m.read("plugins", g.ID)
		if err != nil {
			var ok bool
			s, ok = m.active[g.ID]
			if !ok {
				continue
			}
		}
		active[g.ID] = s
		widgets = append(widgets, s.widget)
	}
	m.active = active
	if !slices.Equal(widgets, m.widgets) {
		close(m.changed)
		m.changed = make(chan struct{})
		m.widgets = widgets
	}
}

func (m *Manager) Snapshot() ([]Widget, <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.widgets, m.changed
}

func (m *Manager) vacant(path string) error {
	err := home.Check(m.root, path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("%s already exists", path)
}

func (m *Manager) Enable(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !plan.ValidID(id) {
		return fs.ErrInvalid
	}
	r, err := m.registry()
	if err != nil {
		return err
	}
	for _, g := range r.Plugins {
		if g.ID == id {
			return errors.New("plugin already enabled")
		}
	}
	src, dst := "imports/"+id, "plugins/"+id
	if err = m.vacant(dst); err != nil {
		return err
	}
	if _, err = m.read("imports", id); err != nil {
		return err
	}
	entries, err := fs.ReadDir(m.root.FS(), src)
	if err != nil {
		return err
	}
	if len(entries) != 2 {
		return errors.New("unexpected plugin files")
	}
	r.Plugins = append(r.Plugins, grant{id, []string{"ui:inspector"}})
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if len(data) > fileLimit {
		return errors.New("registry too large")
	}
	// Promote by rename before publishing the grant. An interrupted promotion is inert.
	if err = m.root.Rename(src, dst); err != nil {
		return err
	}
	if err = home.Atomic(m.root, registryPath, data); err != nil {
		return errors.Join(err, m.root.Rename(dst, src))
	}
	m.refresh(r)
	return nil
}
