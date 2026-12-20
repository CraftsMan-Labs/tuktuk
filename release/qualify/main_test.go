package main

import (
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

func TestRejectsUnapprovedWebConfiguration(t *testing.T) {
	for _, tc := range []struct{ path, old, changed string }{
		{"package.json", `"scripts": {`, `"scripts": {"prebuild:web": "touch ran",`},
		{"package-lock.json", `"packages": {`, `"packages": {"node_modules/extra": {"version": "1.0.0"},`},
		{"package-lock.json", `sha512-EYdf2`, `sha512-AYdf2`},
		{compilerConfig, `"types": []`, `"types": ["extra"]`},
	} {
		t.Run(tc.path+"/"+tc.old, func(t *testing.T) {
			root := fixture(t)
			path := filepath.Join(root, tc.path)
			data := readFixture(t, path)
			changed := strings.Replace(data, tc.old, tc.changed, 1)
			if data == changed {
				t.Fatalf("mutation did not change %s", tc.path)
			}
			writeFixture(t, path, changed, 0o600)
			wantRejection(t, root, tc.path+" does not match", "web")
		})
	}
}

func TestRejectsUnapprovedInstalledGraph(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		mutate     func(*testing.T, string)
	}{
		{"extra package", "unexpected installed npm entry", func(t *testing.T, root string) {
			writeFixture(t, filepath.Join(root, "node_modules/extra/package.json"), `{"name":"extra"}`, 0o600)
		}},
		{"other platform", "unexpected installed npm entry", func(t *testing.T, root string) {
			writeFixture(t, filepath.Join(root, "node_modules/@typescript/typescript-linux-arm64/package.json"), "{}", 0o600)
		}},
		{"changed bin link", "unexpected installed npm executable link", func(t *testing.T, root string) {
			link := filepath.Join(root, "node_modules/.bin/tsc")
			if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../@typescript/typescript-linux-x64/lib/tsc", link); err != nil {
				t.Fatal(err)
			}
		}},
		{"changed npm inventory", "installed npm inventory does not match", func(t *testing.T, root string) {
			writeFixture(t, filepath.Join(root, "node_modules/.package-lock.json"), `{"packages":{"node_modules/extra":{}}}`, 0o600)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t)
			writeFixture(t, filepath.Join(root, native, "lib/tsc"), "#!/bin/sh\ntouch ran\n", 0o700)
			tc.mutate(t, root)
			wantRejection(t, root, tc.want, "web")
		})
	}
}

func TestRejectsAlteredCompilerPayload(t *testing.T) {
	root := t.TempDir()
	compiler := filepath.Join(root, "lib/tsc")
	writeFixture(t, compiler, "reviewed compiler", 0o700)
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte("Dlib\x00Flib/tsc\x0017\x00reviewed compiler")))
	if err := verifyTree(root, pin); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, compiler, "replaced compiler", 0o700)
	if err := verifyTree(root, pin); err == nil {
		t.Fatal("accepted replacement compiler with the same path and size")
	}
	if err := os.Remove(compiler); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "real-compiler")
	writeFixture(t, outside, "reviewed compiler", 0o700)
	if err := os.Symlink(outside, compiler); err != nil {
		t.Fatal(err)
	}
	if err := verifyTree(root, pin); err == nil {
		t.Fatal("accepted a symlink outside the package, even though the bytes match")
	}
}

func TestRejectsAlteredOfflineCompilerArchive(t *testing.T) {
	root := fixture(t)
	archive := filepath.Join(t.TempDir(), "compiler.tgz")
	writeFixture(t, archive, "different archive with a separately approved SHA-256", 0o600)
	wantRejection(t, root, "compiler archive does not match the approved npm integrity pin", "offline-web", archive)
	writeFixture(t, filepath.Join(root, "node_modules/extra/package.json"), "{}", 0o600)
	wantRejection(t, root, "offline source must not contain node_modules", "offline-web", archive)
}

func TestArtifactQualificationRejectsWrongArchitectureAndDynamicLinking(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		machine    elf.Machine
		osabi      elf.OSABI
		program    elf.ProgType
	}{
		{"missing Go build information", "read Go build metadata", elf.EM_X86_64, elf.ELFOSABI_NONE, elf.PT_LOAD},
		{"arm64 static", "Linux amd64 executable", elf.EM_AARCH64, elf.ELFOSABI_NONE, elf.PT_LOAD},
		{"freebsd static", "Linux amd64 executable", elf.EM_X86_64, elf.ELFOSABI_FREEBSD, elf.PT_LOAD},
		{"interpreter", "statically linked", elf.EM_X86_64, elf.ELFOSABI_NONE, elf.PT_INTERP},
		{"dynamic", "statically linked", elf.EM_X86_64, elf.ELFOSABI_NONE, elf.PT_DYNAMIC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A minimal ELF program header is enough; no cross-compiler or linker is needed.
			var data [64 + 56]byte
			copy(data[:], elf.ELFMAG)
			data[4], data[5], data[6] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)
			data[7] = byte(tc.osabi)
			le := binary.LittleEndian
			le.PutUint16(data[16:], uint16(elf.ET_EXEC))
			le.PutUint16(data[18:], uint16(tc.machine))
			le.PutUint32(data[20:], uint32(elf.EV_CURRENT))
			le.PutUint64(data[32:], 64) // program header offset
			le.PutUint16(data[52:], 64) // ELF header size
			le.PutUint16(data[54:], 56) // program header size
			le.PutUint16(data[56:], 1)  // number of program headers
			le.PutUint32(data[64:], uint32(tc.program))
			path := filepath.Join(t.TempDir(), "tuktuk")
			writeFixture(t, path, string(data[:]), 0o700)
			err := checkArtifact(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("artifact check = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestBuildTargetRejectsUnqualifiedGoSettings(t *testing.T) {
	info := debug.BuildInfo{
		Path: "tuktuk/cmd/tuktuk",
		Main: debug.Module{Path: "tuktuk"},
		Settings: []debug.BuildSetting{
			{Key: "GOOS", Value: "linux"},
			{Key: "GOARCH", Value: "amd64"},
			{Key: "GOAMD64", Value: "v1"},
			{Key: "CGO_ENABLED", Value: "0"},
		},
	}
	if err := checkBuildTarget(&info); err != nil {
		t.Fatal(err)
	}
	for i, value := range []string{"freebsd", "arm64", "v2", "1"} {
		old := info.Settings[i].Value
		info.Settings[i].Value = value
		err := checkBuildTarget(&info)
		info.Settings[i].Value = old
		if err == nil || !strings.Contains(err.Error(), info.Settings[i].Key) {
			t.Fatalf("setting %s=%s was not rejected: %v", info.Settings[i].Key, value, err)
		}
	}
	info.Path = "tuktuk/release"
	if err := checkBuildTarget(&info); err == nil {
		t.Fatal("accepted the release tool instead of the service executable")
	}
}

func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, path := range []string{"package.json", "package-lock.json", compilerConfig} {
		writeFixture(t, filepath.Join(root, path), readFixture(t, filepath.Join("../..", path)), 0o600)
	}
	writeFixture(t, filepath.Join(root, dist, "old.js"), "existing assets", 0o600)
	return root
}

func wantRejection(t *testing.T, root, want string, args ...string) {
	t.Helper()
	if err := run(root, args); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%v error = %v, want %q", args, err, want)
	}
	if data := readFixture(t, filepath.Join(root, dist, "old.js")); data != "existing assets" {
		t.Fatalf("rejected build changed the existing assets to %q", data)
	}
	if _, err := os.Lstat(filepath.Join(root, "ran")); !os.IsNotExist(err) {
		t.Fatalf("rejected build invoked the compiler: marker stat = %v", err)
	}
}

func readFixture(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeFixture(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}
