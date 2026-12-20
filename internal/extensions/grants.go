package extensions

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"syscall"

	"tuktuk/internal/home"
	"tuktuk/internal/plan"
)

const transformRegistryName = "transforms.json"
const transformRegistryPath = "plugins/" + transformRegistryName

type transformGrant struct {
	ID             string `json:"id"`
	Permission     string `json:"permission"`
	ManifestDigest string `json:"manifestSha256"`
	UIDigest       string `json:"uiSha256"`
}

type transformRegistry struct {
	Version int              `json:"version"`
	Plugins []transformGrant `json:"plugins"`
}

func validChecksum(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		if b := s[i]; !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return false
		}
	}
	return true
}

func (m storage) readTransformRegistry() ([]byte, error) {
	dir, err := m.root.OpenFile("plugins", os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	fd, err := syscall.Openat(int(dir.Fd()), transformRegistryName, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), transformRegistryPath)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if info.Mode() != 0600 || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		return nil, errors.New("transform registry must be a 0600 regular file owned by the current user with one link")
	}
	data, err := io.ReadAll(io.LimitReader(f, fileLimit+1))
	if len(data) > fileLimit {
		return nil, errors.New("transform registry too large")
	}
	return data, err
}

func (m storage) transformRegistry() (transformRegistry, error) {
	data, err := m.readTransformRegistry()
	if errors.Is(err, fs.ErrNotExist) {
		return transformRegistry{transformVersion, []transformGrant{}}, nil
	}
	if err != nil {
		return transformRegistry{}, err
	}
	var r transformRegistry
	if json.Unmarshal(data, &r, json.RejectUnknownMembers(true)) != nil || r.Version != transformVersion || r.Plugins == nil {
		return transformRegistry{}, errors.New("invalid inspector transform registry")
	}
	seen := make(map[string]bool, len(r.Plugins))
	for _, g := range r.Plugins {
		if !plan.ValidID(g.ID) || seen[g.ID] || g.Permission != transformPermission || !validChecksum(g.ManifestDigest) || !validChecksum(g.UIDigest) {
			return transformRegistry{}, errors.New("invalid inspector transform grant")
		}
		seen[g.ID] = true
	}
	return r, nil
}

func (m *Manager) transformCard(g transformGrant) (snapshot, bool) {
	p, err := m.packageFiles("plugins", g.ID, transformVersion)
	if err != nil {
		return snapshot{}, false
	}
	if old, ok := m.active[g.ID]; ok && old.approval == g &&
		bytes.Equal(old.pkg.manifest, p.manifest) && bytes.Equal(old.pkg.ui, p.ui) {
		return old, true
	}
	if checksum(p.manifest) != g.ManifestDigest || checksum(p.ui) != g.UIDigest || validateManifest(p) != nil {
		return snapshot{}, false
	}
	c, program, err := decodeCard(p)
	if err != nil {
		return snapshot{}, false
	}
	return snapshot{pkg: p, widget: Widget{p.id, c.Title, runTransform(*c.Text, program)}, approval: g}, true
}

func transformGrantIndex(r transformRegistry, id string) int {
	return slices.IndexFunc(r.Plugins, func(g transformGrant) bool { return g.ID == id })
}

// GrantTransform is an offline operator action under the exclusive home lock.
// It installs an inactive v2 package or approves the current installed bytes.
func GrantTransform(root *os.Root, id string) error {
	if !plan.ValidID(id) {
		return fs.ErrInvalid
	}
	m := storage{root}
	r, err := m.registry()
	if err != nil {
		return err
	}
	t, err := m.transformRegistry()
	if err != nil {
		return err
	}
	if slices.ContainsFunc(r.Plugins, func(g grant) bool { return g.ID == id }) {
		return errors.New("plugin has a legacy inspector grant")
	}
	dir, src, dst := "plugins", "", "plugins/"+id
	if err = home.Check(m.root, dst); errors.Is(err, fs.ErrNotExist) {
		dir, src = "imports", "imports/"+id
	} else if err != nil {
		return err
	}
	p, err := m.installable(dir, id, transformVersion)
	if err != nil {
		return err
	}
	g := transformGrant{id, transformPermission, checksum(p.manifest), checksum(p.ui)}
	if i := transformGrantIndex(t, id); i >= 0 {
		t.Plugins[i] = g
	} else {
		t.Plugins = append(t.Plugins, g)
	}
	if err = home.Dir(root, "plugins"); err != nil {
		return err
	}
	return m.publish(transformRegistryPath, t, src, dst)
}

// RevokeTransform is an offline operator action under the exclusive home lock.
// It withdraws a grant without reading unrelated config or deleting the package.
func RevokeTransform(root *os.Root, id string) error {
	if !plan.ValidID(id) {
		return fs.ErrInvalid
	}
	m := storage{root}
	t, err := m.transformRegistry()
	if err != nil {
		return err
	}
	i := transformGrantIndex(t, id)
	if i < 0 {
		return errors.New("no inspector transform grant with that ID")
	}
	t.Plugins = slices.Delete(t.Plugins, i, i+1)
	return m.publish(transformRegistryPath, t, "", "")
}
