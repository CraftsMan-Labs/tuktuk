// Package extensions serves declarative inspector cards and authorized text transforms.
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

// Each package version selects exactly one inspector contribution schema.
const (
	inspectorVersion    = 1
	transformVersion    = 2
	inspectorSlot       = "app.inspector"
	inspectorPermission = "ui:inspector"
	transformPermission = "ui:inspector-transform"
)

func (g grant) inspectorOnly() bool {
	return len(g.Permissions) == 1 && g.Permissions[0] == inspectorPermission
}

type grant struct {
	ID          string   `json:"id"`
	Permissions []string `json:"permissions"`
}
type registry struct {
	Version int     `json:"version"`
	Plugins []grant `json:"plugins"`
}
type manifest struct {
	Version     int      `json:"version"`
	ID          string   `json:"id"`
	Permissions []string `json:"permissions"`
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
type packageData struct {
	id           string
	version      int
	manifest, ui []byte
}

type snapshot struct {
	pkg      packageData
	widget   Widget
	approval transformGrant
}
type storage struct {
	root *os.Root
}

type Manager struct {
	storage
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
	m := &Manager{storage: storage{root}, changed: make(chan struct{})}
	if err := m.Reload(); err != nil {
		return nil, err
	}
	return m, nil
}

func (m storage) registry() (registry, error) {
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
		if !plan.ValidID(g.ID) || seen[g.ID] || !g.inspectorOnly() {
			return registry{}, errors.New("invalid plugin grant")
		}
		seen[g.ID] = true
	}
	return r, nil
}

func validateManifest(p packageData) error {
	var spec manifest
	if !plan.ValidID(p.id) || json.Unmarshal(p.manifest, &spec, json.RejectUnknownMembers(true)) != nil ||
		spec.ID != p.id || spec.Version != p.version {
		return errors.New("invalid inspector manifest")
	}
	return spec.validate()
}

func (spec manifest) validate() error {
	switch spec.Version {
	case inspectorVersion:
		if len(spec.Permissions) == 1 && spec.Permissions[0] == inspectorPermission {
			return nil
		}
	case transformVersion:
		if len(spec.Permissions) == 2 && slices.Contains(spec.Permissions, inspectorPermission) &&
			slices.Contains(spec.Permissions, transformPermission) {
			return nil
		}
	}
	return errors.New("unsupported inspector version or permissions")
}

func (p packageData) validate() error {
	if err := validateManifest(p); err != nil {
		return err
	}
	_, _, err := decodeCard(p)
	return err
}

func decodeCard(p packageData) (card, []instruction, error) {
	var c card
	var program []instruction
	if p.version == inspectorVersion {
		if err := json.Unmarshal(p.ui, &c, json.RejectUnknownMembers(true)); err != nil {
			return card{}, nil, errors.New("invalid inspector card")
		}
	} else {
		var executable struct {
			card
			Transform []instruction `json:"transform"`
		}
		if err := json.Unmarshal(p.ui, &executable, json.RejectUnknownMembers(true)); err != nil {
			return card{}, nil, errors.New("invalid inspector transform card")
		}
		c, program = executable.card, executable.Transform
	}
	if c.Slot != inspectorSlot || strings.TrimSpace(c.Title) == "" || c.Text == nil {
		return card{}, nil, errors.New("invalid inspector card")
	}
	if p.version == transformVersion {
		if len(c.Title) > maxTransformText {
			return card{}, nil, errors.New("inspector transform title too long")
		}
		if err := validateTransform(*c.Text, program); err != nil {
			return card{}, nil, err
		}
	}
	return c, program, nil
}

func (m storage) packageFiles(dir, id string, version int) (packageData, error) {
	p := packageData{id: id, version: version}
	var err error
	prefix := dir + "/" + id + "/"
	p.manifest, err = home.Read(m.root, prefix+"manifest.json", fileLimit)
	if err != nil {
		return packageData{}, err
	}
	p.ui, err = home.Read(m.root, prefix+"ui.json", fileLimit)
	return p, err
}

func (m *Manager) legacyCard(id string) (snapshot, bool) {
	p, err := m.packageFiles("plugins", id, inspectorVersion)
	old, ok := m.active[id]
	// Check present authority before consulting last-good display data.
	if ok && old.pkg.version == inspectorVersion && bytes.Equal(old.pkg.manifest, p.manifest) &&
		err == nil && bytes.Equal(old.pkg.ui, p.ui) {
		return old, true
	}
	if validateManifest(p) != nil {
		return snapshot{}, false
	}
	if err == nil {
		c, _, parseErr := decodeCard(p)
		if parseErr == nil {
			return snapshot{pkg: p, widget: Widget{id, c.Title, *c.Text}}, true
		}
	}
	// Only v1 may keep its last good UI under the same valid v1 authority.
	// An oversized regular card is a bad edit; an absent path is not.
	if !ok || old.pkg.version != inspectorVersion {
		return snapshot{}, false
	}
	if err != nil {
		path := "plugins/" + id + "/ui.json"
		if home.Check(m.root, path) != nil {
			return snapshot{}, false
		}
		info, statErr := m.root.Lstat(path)
		if statErr != nil || !info.Mode().IsRegular() || info.Size() <= fileLimit {
			return snapshot{}, false
		}
	}
	return old, true
}

func (m *Manager) Reload() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.registry()
	t, transformErr := m.transformRegistry()
	if err != nil {
		// The legacy registry must also be readable to rule out a downgrade.
		t = transformRegistry{}
	}
	m.refresh(r, t)
	return errors.Join(err, transformErr)
}

func (m *Manager) refresh(r registry, t transformRegistry) {
	count := len(r.Plugins) + len(t.Plugins)
	active := make(map[string]snapshot, count)
	widgets := make([]Widget, 0, count)
	var legacyIDs map[string]bool
	if len(t.Plugins) != 0 {
		legacyIDs = make(map[string]bool, len(r.Plugins))
	}
	for _, g := range r.Plugins {
		if legacyIDs != nil {
			legacyIDs[g.ID] = true
		}
		if s, ok := m.legacyCard(g.ID); ok {
			active[g.ID] = s
			widgets = append(widgets, s.widget)
		}
	}
	for _, g := range t.Plugins {
		if !legacyIDs[g.ID] {
			if s, ok := m.transformCard(g); ok {
				active[g.ID] = s
				widgets = append(widgets, s.widget)
			}
		}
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

func (m storage) installable(dir, id string, version int) (packageData, error) {
	p, err := m.packageFiles(dir, id, version)
	if err != nil {
		return packageData{}, err
	}
	if err = p.validate(); err != nil {
		return packageData{}, err
	}
	entries, err := fs.ReadDir(m.root.FS(), dir+"/"+id)
	if err != nil {
		return packageData{}, err
	}
	if len(entries) != 2 {
		return packageData{}, errors.New("unexpected plugin files")
	}
	return p, nil
}

func (m storage) publish(path string, authority any, src, dst string) error {
	data, err := json.Marshal(authority)
	if err != nil {
		return err
	}
	if len(data) > fileLimit {
		return errors.New("registry too large")
	}
	// Promote before publishing the grant. An interrupted promotion is inert.
	if src != "" {
		if err = m.root.Rename(src, dst); err != nil {
			return err
		}
	}
	if err = home.Atomic(m.root, path, data); err != nil && src != "" {
		return errors.Join(err, m.root.Rename(dst, src))
	}
	return err
}

func (m *Manager) Enable(id string) error {
	return m.enable(id, "")
}

func (m *Manager) enable(id, revision string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !plan.ValidID(id) {
		return fs.ErrInvalid
	}
	r, err := m.registry()
	if err != nil {
		return err
	}
	t, err := m.transformRegistry()
	if err != nil {
		return err
	}
	authority := authorities{r, t}
	if authority.granted(id) {
		if revision == "" {
			return errors.New("plugin already enabled")
		}
		return ErrChanged
	}
	src, dst := "imports/"+id, "plugins/"+id
	if revision != "" {
		card, err := m.reviewed(authority, id, revision)
		if err != nil {
			return err
		}
		if card.Version != inspectorVersion {
			return errors.New("transforms require an offline grant")
		}
		if card.State == "disabled" {
			src = ""
		}
	} else {
		if err = m.vacant(dst); err != nil {
			return err
		}
		if _, err = m.installable("imports", id, inspectorVersion); err != nil {
			return err
		}
	}
	r.Plugins = append(r.Plugins, grant{id, []string{inspectorPermission}})
	if err = m.publish(registryPath, r, src, dst); err != nil {
		return err
	}
	m.refresh(r, t)
	return nil
}
