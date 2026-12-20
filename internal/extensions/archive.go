package extensions

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"

	"tuktuk/internal/home"
	"tuktuk/internal/plan"
)

const MaxArchive = 1 << 20

type descriptor struct {
	Version int               `json:"version"`
	ID      string            `json:"id"`
	Files   map[string]string `json:"files"`
}

func checksum(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func (m *Manager) Export(id string) ([]byte, error) {
	m.mu.Lock()
	s, ok := m.active[id]
	m.mu.Unlock()
	if !ok {
		return nil, errors.New("no validated enabled plugin with that ID")
	}
	files := map[string][]byte{"manifest.json": s.pkg.manifest, "ui.json": s.pkg.ui}
	d := descriptor{s.pkg.version, id, map[string]string{}}
	for name, data := range files {
		d.Files[name] = checksum(data)
	}
	meta, err := json.Marshal(d, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	files["package.json"] = meta
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for _, name := range []string{"package.json", "manifest.json", "ui.json"} {
		w, err := writer.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err = w.Write(files[name]); err != nil {
			return nil, err
		}
	}
	if err = writer.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func unpack(data []byte) (packageData, error) {
	if len(data) > MaxArchive {
		return packageData{}, errors.New("archive too large")
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return packageData{}, err
	}
	if len(z.File) != 3 {
		return packageData{}, errors.New("expected exactly three package files")
	}
	files := map[string][]byte{}
	// The three per-file limits together are stricter than the 1 MiB package limit.
	for _, entry := range z.File {
		switch entry.Name {
		case "manifest.json", "ui.json", "package.json":
		default:
			return packageData{}, errors.New("unexpected package path")
		}
		if _, seen := files[entry.Name]; seen || !entry.Mode().IsRegular() || entry.UncompressedSize64 > fileLimit {
			return packageData{}, errors.New("duplicate, unsafe or oversized package entry")
		}
		f, err := entry.Open()
		if err != nil {
			return packageData{}, err
		}
		b, err := io.ReadAll(io.LimitReader(f, fileLimit+1))
		f.Close()
		if err != nil || len(b) > fileLimit {
			return packageData{}, errors.New("invalid package entry")
		}
		files[entry.Name] = b
	}
	var d descriptor
	if json.Unmarshal(files["package.json"], &d, json.RejectUnknownMembers(true)) != nil ||
		(d.Version != inspectorVersion && d.Version != transformVersion) || !plan.ValidID(d.ID) || len(d.Files) != 2 {
		return packageData{}, errors.New("invalid package descriptor")
	}
	for _, name := range []string{"manifest.json", "ui.json"} {
		if d.Files[name] != checksum(files[name]) {
			return packageData{}, errors.New("package digest mismatch")
		}
	}
	p := packageData{id: d.ID, version: d.Version, manifest: files["manifest.json"], ui: files["ui.json"]}
	return p, p.validate()
}

func (m *Manager) Import(data []byte) (string, error) {
	p, err := unpack(data)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	id := p.id
	dst := "imports/" + id
	if err = m.vacant(dst); err != nil {
		return "", err
	}
	if err = m.vacant("plugins/" + id); err != nil {
		return "", err
	}
	if err := m.place(p, dst, false); err != nil {
		return "", err
	}
	return id, nil
}

func (m *Manager) place(p packageData, dst string, replace bool) error {
	tmp := "imports/.stage-" + home.Token(16)
	if err := m.root.Mkdir(tmp, 0700); err != nil {
		return err
	}
	defer m.root.RemoveAll(tmp)
	for name, b := range map[string][]byte{"manifest.json": p.manifest, "ui.json": p.ui} {
		if err := home.Atomic(m.root, tmp+"/"+name, b); err != nil {
			return err
		}
	}
	if replace {
		return m.retire(dst, tmp)
	}
	return m.root.Rename(tmp, dst)
}
