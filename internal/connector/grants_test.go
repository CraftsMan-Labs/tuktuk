package connector_test

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"tuktuk/internal/connector"
)

var (
	secretA = strings.Repeat("ab", 32)
	secretB = strings.Repeat("cd", 32)
	crm     = `{"secret":"` + secretA + `","adapter":"salesforce","event":"case_updated","planId":"cases","callback":{"event":"case_ack","signal":"confirmed","key":"order"}}`
	config  = `{"crm":` + crm + `}`
)

func testRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root, filepath.Join(dir, "connectors.json")
}

func writeConfig(t *testing.T, file, contents string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadPrivateRegistry(t *testing.T) {
	root, file := testRoot(t)
	if registry, err := connector.Load(root); err != nil || len(registry) != 0 {
		t.Fatalf("missing registry: %v, %v", registry, err)
	}
	writeConfig(t, file, config+strings.Repeat(" ", (64<<10)-len(config)))
	if err := os.Chmod(file, 0400); err != nil {
		t.Fatal(err)
	}
	registry, err := connector.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(registry["crm"])
	want := `{"source":"crm","adapter":"salesforce","event":"case_updated","planId":"cases","callback":{"event":"case_ack","signal":"confirmed","key":"order"}}`
	if err != nil || string(data) != want {
		t.Fatalf("public grant: %s, %v", data, err)
	}
	for _, diagnostic := range []string{fmt.Sprintf("%+v", registry), fmt.Sprintf("%#v", registry)} {
		if strings.Contains(diagnostic, secretA) || strings.Contains(diagnostic, "171 171 171") || strings.Contains(diagnostic, "0xab, 0xab") {
			t.Fatal("diagnostic exposed key material")
		}
	}
}

func TestLoadRejectsInvalidRegistry(t *testing.T) {
	for name, data := range map[string]string{
		"non-object registry":     `[]`,
		"null registry":           `null`,
		"null grant":              `{"crm":null}`,
		"trailing value":          config + `{}`,
		"oversized":               config + strings.Repeat(" ", (64<<10)-len(config)+1),
		"duplicate source":        `{"crm":` + crm + `,"crm":` + crm + `}`,
		"duplicate key":           `{"crm":` + crm + `,"other":` + crm + `}`,
		"invalid source":          strings.Replace(config, `"crm"`, `"`+secretA+`/"`, 1),
		"unknown field":           strings.Replace(config, `"secret"`, `"`+secretA+`"`, 1),
		"duplicate field":         strings.Replace(config, `"event":`, `"event":"other","event":`, 1),
		"wrong member casing":     strings.Replace(config, `"planId"`, `"PlanId"`, 1),
		"null key":                strings.Replace(config, `"`+secretA+`"`, `null`, 1),
		"uppercase key":           strings.Replace(config, secretA, strings.ToUpper(secretA), 1),
		"short key":               strings.Replace(config, secretA, secretA[2:], 1),
		"non-hex key":             strings.Replace(config, secretA, "gg"+secretA[2:], 1),
		"unknown adapter":         strings.Replace(config, `"salesforce"`, `"other"`, 1),
		"invalid plan":            strings.Replace(config, `"cases"`, `"../cases"`, 1),
		"invalid event":           strings.Replace(config, `"case_updated"`, `"case.updated"`, 1),
		"null callback":           `{"crm":{"secret":"` + secretA + `","adapter":"generic","event":"start","planId":"p","callback":null}}`,
		"null callback key":       strings.Replace(config, `"order"`, `null`, 1),
		"unknown callback field":  strings.Replace(config, `"signal"`, `"step"`, 1),
		"duplicated callback key": strings.Replace(config, `"key":`, `"key":"other","key":`, 1),
		"ambiguous callback":      strings.Replace(config, `"case_ack"`, `"case_updated"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			root, file := testRoot(t)
			writeConfig(t, file, data)
			registry, err := connector.Load(root)
			if err == nil || len(registry) != 0 {
				t.Fatal("accepted invalid registry")
			}
			if strings.Contains(err.Error(), secretA) || strings.Contains(err.Error(), strings.ToUpper(secretA)) {
				t.Fatal("error exposed key material")
			}
		})
	}
}

func TestLoadRejectsUnsafeFiles(t *testing.T) {
	for _, name := range []string{"symlink", "dangling symlink", "hardlink", "group-readable", "directory", "fifo"} {
		t.Run(name, func(t *testing.T) {
			root, file := testRoot(t)
			other := file + ".other"
			if name == "symlink" || name == "hardlink" {
				writeConfig(t, other, config)
			}
			var err error
			switch name {
			case "symlink", "dangling symlink":
				err = os.Symlink(filepath.Base(other), file)
			case "hardlink":
				err = os.Link(other, file)
			case "group-readable":
				writeConfig(t, file, config)
				err = os.Chmod(file, 0640)
			case "directory":
				err = os.Mkdir(file, 0700)
			case "fifo":
				err = syscall.Mkfifo(file, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := connector.Load(root); err == nil {
				t.Fatal("accepted unsafe registry file")
			}
		})
	}
}

func TestSignAndVerify(t *testing.T) {
	root, file := testRoot(t)
	other := strings.Replace(crm, secretA, secretB, 1)
	writeConfig(t, file, `{"crm":`+crm+`,"other":`+other+`}`)
	registry, err := connector.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	grant := registry["crm"]
	now := time.Unix(1700000000, 0)
	body := []byte("{ \"x\" : 1 }\n")
	stamp := "1700000000"
	const expected = "sha256=a6f90c183a54b767fc29d6eb1f0e0b7da686c09e41bca1439407699110b94580"
	if signature := grant.Sign(stamp, body); signature != expected {
		t.Fatalf("unexpected wire signature: %s", signature)
	}
	for _, tc := range []struct {
		stamp string
		valid bool
	}{
		{"1699999700", true}, {"1700000300", true},
		{"1699999699", false}, {"1700000301", false},
		{"01700000000", false}, {"+1700000000", false}, {"1700000000 ", false},
		{"-9223372036854775808", false}, {"9223372036854775807", false},
	} {
		if grant.Verify(tc.stamp, grant.Sign(tc.stamp, body), body, now) != tc.valid {
			t.Errorf("incorrect freshness or canonicality for %q", tc.stamp)
		}
	}
	if !grant.Verify(stamp, expected, body, now) {
		t.Fatal("rejected correct signature")
	}
	for name, valid := range map[string]bool{
		"changed body":        grant.Verify(stamp, expected, []byte(`{"x":1}`), now),
		"changed timestamp":   grant.Verify("1700000001", expected, body, now),
		"uppercase signature": grant.Verify(stamp, "sha256="+strings.ToUpper(strings.TrimPrefix(expected, "sha256=")), body, now),
		"truncated signature": grant.Verify(stamp, expected[:len(expected)-1], body, now),
		"wrong prefix":         grant.Verify(stamp, strings.TrimPrefix(expected, "sha256="), body, now),
		"wrong source":         registry["other"].Verify(stamp, expected, body, now),
		"absent grant":         registry["missing"].Verify(stamp, expected, body, now),
	} {
		if valid {
			t.Errorf("accepted %s", name)
		}
	}

	writeConfig(t, file, `{"crm":`+other+`}`)
	rotated, err := connector.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if rotated["crm"].Verify(stamp, expected, body, now) || !rotated["crm"].Verify(stamp, rotated["crm"].Sign(stamp, body), body, now) {
		t.Fatal("reloaded registry did not replace the old key")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if revoked, err := connector.Load(root); err != nil || len(revoked) != 0 {
		t.Fatalf("revoked registry: %v, %v", revoked, err)
	}
}
