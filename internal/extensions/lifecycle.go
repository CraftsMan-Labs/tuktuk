package extensions

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"slices"
	"strings"

	"tuktuk/internal/home"
	"tuktuk/internal/plan"
)

var ErrChanged = errors.New("plugin state or contents changed")

type CardInfo struct {
	ID       string `json:"id"`
	Version  int    `json:"version"`
	State    string `json:"state"`
	Revision string `json:"revision"`
}

type Preview struct {
	CardInfo
	Title       string   `json:"title"`
	Text        string   `json:"text"`
	Permissions []string `json:"permissions"`
}

type authorities struct {
	legacy     registry
	transforms transformRegistry
}

func (m *Manager) authorities() (authorities, error) {
	r, err := m.registry()
	if err != nil {
		return authorities{}, err
	}
	t, err := m.transformRegistry()
	return authorities{r, t}, err
}

func (a authorities) granted(id string) bool {
	return slices.ContainsFunc(a.legacy.Plugins, func(g grant) bool { return g.ID == id }) || transformGrantIndex(a.transforms, id) >= 0
}

func (p packageData) preview(state string) (Preview, error) {
	var spec manifest
	if json.Unmarshal(p.manifest, &spec, json.RejectUnknownMembers(true)) != nil || spec.ID != p.id {
		return Preview{}, fs.ErrInvalid
	}
	p.version = spec.Version
	if err := spec.validate(); err != nil {
		return Preview{}, err
	}
	c, _, err := decodeCard(p)
	if err != nil {
		return Preview{}, err
	}
	// A preview is a compare-and-swap token, not a permission. Bind the
	// state too: a disable must invalidate a prior enabled review.
	revision := checksum([]byte(state + checksum(p.manifest) + checksum(p.ui)))
	return Preview{CardInfo{p.id, p.version, state, revision}, c.Title, *c.Text, spec.Permissions}, nil
}

func PreviewArchive(data []byte) (Preview, error) {
	p, err := unpack(data)
	if err != nil {
		return Preview{}, err
	}
	return p.preview("archive")
}

// The caller holds the manager lock. Refuse ambiguous installations, links,
// extra files, and packages that would inherit a different type of grant.
func (m *Manager) preview(a authorities, id string) (Preview, error) {
	if !plan.ValidID(id) {
		return Preview{}, fs.ErrInvalid
	}
	dir, state := "plugins", "disabled"
	if err := home.Check(m.root, "plugins/"+id); errors.Is(err, fs.ErrNotExist) {
		dir, state = "imports", "inactive"
	} else if err != nil {
		return Preview{}, err
	} else if err := m.vacant("imports/" + id); err != nil {
		return Preview{}, err
	}
	if a.granted(id) {
		if dir == "imports" {
			return Preview{}, ErrChanged
		}
		state = "enabled"
		if transformGrantIndex(a.transforms, id) < 0 {
			// A malformed v1 text edit can leave the last valid card on
			// display. Allow the operator to withdraw that permission.
			current, ok := m.legacyCard(id)
			if !ok {
				return Preview{}, ErrChanged
			}
			return current.pkg.preview(state)
		}
	}
	p, err := m.packageFiles(dir, id, 0)
	if err != nil {
		return Preview{}, err
	}
	if state != "enabled" {
		entries, err := fs.ReadDir(m.root.FS(), dir+"/"+id)
		if err != nil || len(entries) != 2 {
			return Preview{}, fs.ErrInvalid
		}
		return p.preview(state)
	}
	g := a.transforms.Plugins[transformGrantIndex(a.transforms, id)]
	card, err := p.preview(state)
	if err != nil || card.Version != transformVersion || checksum(p.ui) != g.UIDigest || checksum(p.manifest) != g.ManifestDigest {
		return Preview{}, ErrChanged
	}
	return card, nil
}

func (m *Manager) Cards() ([]CardInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, err := m.authorities()
	if err != nil {
		return nil, err
	}
	cards := []CardInfo{}
	for _, dir := range []string{"imports", "plugins"} {
		entries, err := fs.ReadDir(m.root.FS(), dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() || !plan.ValidID(entry.Name()) {
				continue
			}
			if c, err := m.preview(a, entry.Name()); err == nil {
				cards = append(cards, c.CardInfo)
			}
		}
	}
	slices.SortFunc(cards, func(x, y CardInfo) int { return strings.Compare(x.ID, y.ID) })
	return cards, nil
}

func (m *Manager) Preview(id string) (Preview, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, err := m.authorities()
	if err != nil {
		return Preview{}, err
	}
	return m.preview(a, id)
}

func (m *Manager) reviewed(a authorities, id, revision string) (Preview, error) {
	c, err := m.preview(a, id)
	if err != nil || c.Revision != revision {
		return Preview{}, ErrChanged
	}
	return c, nil
}

func (m *Manager) EnableRevision(id, revision string) error {
	if revision == "" {
		return ErrChanged
	}
	return m.enable(id, revision)
}

func (m *Manager) Disable(id, revision string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, err := m.authorities()
	if err != nil {
		return err
	}
	c, err := m.reviewed(a, id, revision)
	if err != nil || c.State != "enabled" || c.Version != inspectorVersion {
		return ErrChanged
	}
	a.legacy.Plugins = slices.DeleteFunc(a.legacy.Plugins, func(g grant) bool { return g.ID == id })
	if err = m.publish(registryPath, a.legacy, "", ""); err != nil {
		return err
	}
	m.refresh(a.legacy, a.transforms)
	return nil
}

func (m *Manager) Remove(id, revision string) error {
	return m.replaceInactive(id, revision, nil)
}

func (m *Manager) Update(id, revision string, data []byte) error {
	p, err := unpack(data)
	if err != nil || p.id != id {
		return fs.ErrInvalid
	}
	return m.replaceInactive(id, revision, &p)
}

func (m *Manager) replaceInactive(id, revision string, replacement *packageData) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, err := m.authorities()
	if err != nil {
		return err
	}
	c, err := m.reviewed(a, id, revision)
	if err != nil || a.granted(id) {
		return ErrChanged
	}
	path := "plugins/" + id
	if c.State == "inactive" {
		path = "imports/" + id
	}
	if replacement == nil {
		return m.retire(path, "")
	}
	if replacement.version != c.Version {
		return fs.ErrInvalid
	}
	return m.place(*replacement, path, true)
}

// Only inactive packages reach this point. Move the old directory aside
// before publishing the complete replacement, and never recursively delete
// user-supplied directories, even if a concurrent edit adds another file.
func (m *Manager) retire(path, replacement string) error {
	old := "imports/.retired-" + home.Token(16)
	if err := m.root.Rename(path, old); err != nil {
		return err
	}
	if err := home.Check(m.root, old); err != nil {
		return errors.Join(err, m.root.Rename(old, path))
	}
	if replacement != "" {
		if err := m.root.Rename(replacement, path); err != nil {
			return errors.Join(err, m.root.Rename(old, path))
		}
	}
	return errors.Join(m.root.Remove(old+"/manifest.json"), m.root.Remove(old+"/ui.json"), m.root.Remove(old))
}
