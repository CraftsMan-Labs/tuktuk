package extensions

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
	"testing"
)

const transformMeta = `{"version":2,"id":"notes","permissions":["ui:inspector","ui:inspector-transform"]}`
const transformPanel = `{"slot":"app.inspector","title":"Notes","text":"  $TUKTUK_TEST_SECRET ./private.txt https://example.invalid <b>text</b>  ","transform":[{"op":"prefix","text":"  "},{"op":"trim"},{"op":"prefix","text":"["},{"op":"suffix","text":"]"}]}`
const transformed = `[$TUKTUK_TEST_SECRET ./private.txt https://example.invalid <b>text</b>]`
const legacyGrant = `{"version":1,"plugins":[{"id":"notes","permissions":["ui:inspector"]}]}`

func syntheticPackage(t *testing.T, version int, manifest, ui string) []byte {
	t.Helper()
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	desc := fmt.Sprintf(`{"version":%d,"id":"notes","files":{"manifest.json":"%s","ui.json":"%s"}}`, version, checksum([]byte(manifest)), checksum([]byte(ui)))
	for _, entry := range [][2]string{{"package.json", desc}, {"manifest.json", manifest}, {"ui.json", ui}} {
		w, err := z.Create(entry[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write([]byte(entry[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func grantedTransform(t *testing.T) *Manager {
	t.Helper()
	m := manager(t)
	if _, err := m.Import(syntheticPackage(t, 2, transformMeta, transformPanel)); err != nil {
		t.Fatal(err)
	}
	approveTransform(t, m)
	return m
}

func approveTransform(t *testing.T, m *Manager) {
	t.Helper()
	if err := GrantTransform(m.root, "notes"); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
}

func expectText(t *testing.T, m *Manager, text string) {
	t.Helper()
	if got, _ := m.Snapshot(); len(got) != 1 || got[0] != (Widget{"notes", "Notes", text}) {
		t.Fatalf("unexpected inspector widgets: %+v", got)
	}
}

func expectInactive(t *testing.T, m *Manager) {
	t.Helper()
	if got, _ := m.Snapshot(); len(got) != 0 {
		t.Fatalf("inactive package displayed: %+v", got)
	}
	if _, err := m.Export("notes"); err == nil {
		t.Fatal("inactive package was exported")
	}
}

func TestTransformPackageRoundTrip(t *testing.T) {
	t.Setenv("TUKTUK_TEST_SECRET", "environment sentinel")
	src, dst := manager(t), manager(t)
	put(t, src, "private.txt", "file sentinel")
	if _, err := src.Import(syntheticPackage(t, 2, transformMeta, transformPanel)); err != nil {
		t.Fatal(err)
	}
	approveTransform(t, src)
	expectText(t, src, transformed)
	archive, err := src.Export("notes")
	if err != nil {
		t.Fatal(err)
	}
	if id, err := dst.Import(archive); err != nil || id != "notes" {
		t.Fatal(id, err)
	}
	if err = dst.Reload(); err != nil {
		t.Fatal(err)
	}
	expectInactive(t, dst)
	if err = dst.Enable("notes"); err == nil {
		t.Fatal("legacy enable granted execution")
	}
	expectInactive(t, dst)
	approveTransform(t, dst)
	expectText(t, dst, transformed)
	reopened, err := Open(dst.root)
	if err != nil {
		t.Fatal(err)
	}
	expectText(t, reopened, transformed)
	_, changed := dst.Snapshot()
	if err = RevokeTransform(dst.root, "notes"); err != nil {
		t.Fatal(err)
	}
	if err = dst.Reload(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("revocation did not invalidate the display")
	}
	expectInactive(t, dst)
	if err = reopened.Reload(); err != nil {
		t.Fatal(err)
	}
	expectInactive(t, reopened)
	if err = dst.Enable("notes"); err == nil {
		t.Fatal("legacy enable reactivated a revoked transform")
	}
}

func TestTransformReloadRequiresCurrentAuthority(t *testing.T) {
	for _, tc := range []struct{ name, path, contents string }{
		{"program edited", "plugins/notes/ui.json", strings.Replace(transformPanel, "<b>text</b>", "unapproved", 1)},
		{"malformed card", "plugins/notes/ui.json", "{"},
		{"unknown manifest version", "plugins/notes/manifest.json", strings.Replace(transformMeta, `"version":2`, `"version":9`, 1)},
		{"permission removed", "plugins/notes/manifest.json", meta},
		{"grant revoked", transformRegistryPath, `{"version":2,"plugins":[]}`},
		{"grant registry missing", transformRegistryPath, ""},
		{"grant registry downgraded", transformRegistryPath, `{"version":1,"plugins":[]}`},
		{"unknown grant capability", transformRegistryPath, fmt.Sprintf(`{"version":2,"plugins":[{"id":"notes","permission":"ui:inspector","manifestSha256":"%s","uiSha256":"%s"}]}`, checksum([]byte(transformMeta)), checksum([]byte(transformPanel)))},
		{"legacy grant inserted", registryPath, legacyGrant},
		{"legacy authority malformed", registryPath, "{"},
		{"pinned incompatible manifest", transformRegistryPath, fmt.Sprintf(`{"version":2,"plugins":[{"id":"notes","permission":"ui:inspector-transform","manifestSha256":"%s","uiSha256":"%s"}]}`, checksum([]byte(meta)), checksum([]byte(transformPanel)))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := grantedTransform(t)
			expectText(t, m, transformed)
			_, changed := m.Snapshot()
			if tc.name == "pinned incompatible manifest" {
				put(t, m, "plugins/notes/manifest.json", meta)
			}
			if tc.contents == "" {
				if err := m.root.Remove(tc.path); err != nil {
					t.Fatal(err)
				}
			} else {
				put(t, m, tc.path, tc.contents)
			}
			m.Reload()
			expectInactive(t, m)
			select {
			case <-changed:
			default:
				t.Fatal("stale executable result did not invalidate")
			}
		})
	}
}

func TestTransformEditedBytesRequireNewGrant(t *testing.T) {
	m := grantedTransform(t)
	put(t, m, "plugins/notes/ui.json", strings.Replace(transformPanel, "<b>text</b>", "edited", 1))
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	expectInactive(t, m)
	approveTransform(t, m)
	expectText(t, m, strings.Replace(transformed, "<b>text</b>", "edited", 1))
}

func transformUI(text, program string) string {
	return fmt.Sprintf(`{"slot":"app.inspector","title":"Notes","text":%q,"transform":%s}`, text, program)
}

func TestTransformRejectsMalformedPackagesWithoutStaging(t *testing.T) {
	trim := `[{"op":"trim"}]`
	for _, tc := range []struct {
		name         string
		version      int
		manifest, ui string
	}{
		{"descriptor downgraded", 1, transformMeta, transformPanel},
		{"manifest downgraded", 2, meta, transformPanel},
		{"unknown descriptor version", 3, transformMeta, transformPanel},
		{"v1 program", 1, meta, transformPanel},
		{"missing capability", 2, strings.Replace(transformMeta, `,"ui:inspector-transform"`, "", 1), transformPanel},
		{"host capability", 2, strings.Replace(transformMeta, `"ui:inspector-transform"`, `"host:read"`, 1), transformPanel},
		{"missing program", 2, transformMeta, panel},
		{"empty program", 2, transformMeta, transformUI("text", `[]`)},
		{"loop", 2, transformMeta, transformUI("text", `[{"op":"loop"}]`)},
		{"callback", 2, transformMeta, transformUI("text", `[{"op":"call"}]`)},
		{"run data", 2, transformMeta, transformUI("text", `[{"op":"run"}]`)},
		{"filesystem", 2, transformMeta, transformUI("text", `[{"op":"read","text":"private.txt"}]`)},
		{"network", 2, transformMeta, transformUI("text", `[{"op":"fetch","text":"https://example.invalid"}]`)},
		{"environment", 2, transformMeta, transformUI("text", `[{"op":"env","text":"TUKTUK_TEST_SECRET"}]`)},
		{"clock", 2, transformMeta, transformUI("text", `[{"op":"now"}]`)},
		{"unknown field", 2, transformMeta, transformUI("text", `[{"op":"trim","run":"id"}]`)},
		{"invalid operand", 2, transformMeta, transformUI("text", `[{"op":"prefix","text":null}]`)},
		{"unexpected operand", 2, transformMeta, transformUI("text", `[{"op":"trim","text":null}]`)},
		{"too many steps", 2, transformMeta, transformUI("text", `[`+strings.Repeat(`{"op":"trim"},`, 16)+`{"op":"trim"}]`)},
		{"literal exceeds byte limit", 2, transformMeta, transformUI("text", fmt.Sprintf(`[{"op":"prefix","text":%q}]`, strings.Repeat("é", 129)))},
		{"input exceeds byte limit", 2, transformMeta, transformUI(strings.Repeat("é", 2049), trim)},
		{"output exceeds byte limit", 2, transformMeta, transformUI(strings.Repeat("é", 2048), `[{"op":"suffix","text":"!"}]`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := manager(t)
			if _, err := m.Import(syntheticPackage(t, tc.version, tc.manifest, tc.ui)); err == nil {
				t.Fatal("import accepted malformed package")
			}
			if _, err := m.Import(syntheticPackage(t, 2, transformMeta, transformPanel)); err != nil {
				t.Fatalf("malformed import blocked a valid retry: %v", err)
			}
		})
	}
}

func TestTransformBudgetExactLimits(t *testing.T) {
	m := manager(t)
	input := strings.Repeat("é", 1920)
	literal := strings.Repeat("x", 256)
	program := fmt.Sprintf(`[%s{"op":"suffix","text":%q}]`, strings.Repeat(`{"op":"trim"},`, 15), literal)
	if _, err := m.Import(syntheticPackage(t, 2, transformMeta, transformUI(input, program))); err != nil {
		t.Fatal(err)
	}
	approveTransform(t, m)
	expectText(t, m, input+literal)
}

func TestLegacyAuthorityCannotRetainExecutableCard(t *testing.T) {
	m := grantedTransform(t)
	put(t, m, registryPath, legacyGrant)
	put(t, m, "plugins/notes/manifest.json", meta)
	put(t, m, "plugins/notes/ui.json", "{")
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	expectInactive(t, m)
	put(t, m, "plugins/notes/ui.json", panel)
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	expectText(t, m, "original")
}

func TestTransformRegistryRejectsUnsafeFiles(t *testing.T) {
	for _, kind := range []string{"exposed mode", "hardlink", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			m := grantedTransform(t)
			switch kind {
			case "exposed mode":
				if err := m.root.Chmod(transformRegistryPath, 0644); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := m.root.Link(transformRegistryPath, "plugins/linked.json"); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := m.root.Rename(transformRegistryPath, "plugins/linked.json"); err != nil {
					t.Fatal(err)
				}
				if err := m.root.Symlink("linked.json", transformRegistryPath); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.Reload(); err == nil {
				t.Fatal("reload accepted unsafe transform grant file")
			}
			expectInactive(t, m)
		})
	}
}
