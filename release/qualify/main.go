// Command qualify checks build inputs before compiling the browser assets.
package main

import (
	"crypto/sha256"
	"crypto/sha512"
	"debug/buildinfo"
	"debug/elf"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
)

const (
	manifestPin    = "9629ec0189e2fd73fdf2225b858cd568616a03d6d10be01a84c9ea6cc70564bd"
	lockPin        = "3fd958dc910393c86bb42f02d6125e1932bc9e1164aab264b4ec2a15127d9749"
	compilerConfig = "web/tsconfig.json"
	configPin      = "d8542f9c7ab987c36b76e0a7f8c58016705365c1194d4ae6f486ae91177177f8"

	wrapper    = "node_modules/typescript"
	native     = "node_modules/@typescript/typescript-linux-x64"
	wrapperPin = "b668a815b4f64abe66e2f920aca146ca987cb27c22d41e66ea137ffa5656bde9"
	nativePin  = "394809061200d262cfd1cd2578940c0f214dbdc335e94011d8e5ce5a38bfb686"

	dist = "internal/web/dist"
)

type lockfile struct {
	Packages map[string]map[string]any
}

func main() {
	if err := run(".", os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "qualify:", err)
		os.Exit(1)
	}
}

func run(root string, args []string) error {
	switch {
	case len(args) == 1 && args[0] == "web":
		lock, err := approvedConfig(root)
		if err != nil {
			return err
		}
		if err := checkInstalled(root, lock); err != nil {
			return err
		}
		return compileWeb(root, filepath.Join(root, native, "lib/tsc"))
	case len(args) == 2 && args[0] == "offline-web":
		lock, err := approvedConfig(root)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(filepath.Join(root, "node_modules")); err == nil {
			return fmt.Errorf("offline source must not contain node_modules")
		} else if !os.IsNotExist(err) {
			return err
		}
		integrity, _ := lock.Packages[native]["integrity"].(string)
		return fromArchive(root, args[1], integrity)
	case len(args) == 2 && args[0] == "artifact":
		return checkArtifact(args[1])
	default:
		return fmt.Errorf("usage: qualify web | offline-web COMPILER_ARCHIVE | artifact EXECUTABLE")
	}
}

func approvedConfig(root string) (lockfile, error) {
	var lock lockfile
	for _, entry := range []struct{ path, pin string }{
		{"package.json", manifestPin}, {"package-lock.json", lockPin}, {compilerConfig, configPin},
	} {
		data, err := readMetadata(filepath.Join(root, entry.path))
		if err != nil {
			return lock, err
		}
		if fmt.Sprintf("%x", sha256.Sum256(data)) != entry.pin {
			return lock, fmt.Errorf("%s does not match the approved build configuration", entry.path)
		}
		if entry.path == "package-lock.json" {
			if err := json.Unmarshal(data, &lock); err != nil {
				return lock, fmt.Errorf("read %s: %w", entry.path, err)
			}
		}
	}
	return lock, nil
}

func readMetadata(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, fmt.Errorf("%s is not a regular build metadata file of at most 1 MiB", path)
	}
	return os.ReadFile(path)
}

func checkInstalled(root string, approved lockfile) error {
	modules := filepath.Join(root, "node_modules")
	if err := checkEntries(modules, map[string]fs.FileMode{
		"typescript": fs.ModeDir, "@typescript": fs.ModeDir, ".bin": fs.ModeDir, ".package-lock.json": 0,
	}); err != nil {
		return err
	}
	if err := checkEntries(filepath.Join(modules, "@typescript"), map[string]fs.FileMode{"typescript-linux-x64": fs.ModeDir}); err != nil {
		return err
	}

	if data, err := readMetadata(filepath.Join(modules, ".package-lock.json")); err == nil {
		var installed lockfile
		if err := json.Unmarshal(data, &installed); err != nil {
			return fmt.Errorf("read installed npm inventory: %w", err)
		}
		if len(installed.Packages) != 2 ||
			!reflect.DeepEqual(installed.Packages[wrapper], approved.Packages[wrapper]) ||
			!reflect.DeepEqual(installed.Packages[native], approved.Packages[native]) {
			return fmt.Errorf("installed npm inventory does not match the approved packages")
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	bin := filepath.Join(modules, ".bin")
	if err := checkEntries(bin, map[string]fs.FileMode{"tsc": fs.ModeSymlink}); err == nil {
		if target, err := os.Readlink(filepath.Join(bin, "tsc")); err != nil || target != "../typescript/bin/tsc" {
			return fmt.Errorf("unexpected installed npm executable link: %s", filepath.Join(bin, "tsc"))
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	for _, entry := range []struct{ dir, pin string }{{wrapper, wrapperPin}, {native, nativePin}} {
		if err := verifyTree(filepath.Join(root, entry.dir), entry.pin); err != nil {
			return err
		}
	}
	fmt.Println("npm build packages: typescript@7.0.2, @typescript/typescript-linux-x64@7.0.2")
	return nil
}

func checkEntries(dir string, allowed map[string]fs.FileMode) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("expected a real package directory: %s", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if mode, ok := allowed[entry.Name()]; !ok || entry.Type() != mode {
			return fmt.Errorf("unexpected installed npm entry: %s", filepath.Join(dir, entry.Name()))
		}
	}
	return nil
}

// Package fingerprints cover the extracted paths and contents, not timestamps or ownership.
func verifyTree(root, pin string) error {
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			if !entry.IsDir() {
				return fmt.Errorf("expected a real package directory: %s", root)
			}
			return nil
		}
		name := filepath.ToSlash(path[len(root)+1:])
		if entry.IsDir() {
			fmt.Fprintf(h, "D%s\x00", name)
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("unexpected npm package file type: %s", path)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		fmt.Fprintf(h, "F%s\x00%d\x00", name, info.Size())
		n, err := io.Copy(h, file)
		if err == nil && n != info.Size() {
			return fmt.Errorf("npm package file changed size while checking: %s", path)
		}
		return err
	})
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != pin {
		return fmt.Errorf("%s contents do not match the approved npm package", root)
	}
	return nil
}

func fromArchive(root, archive, integrity string) error {
	file, err := os.Open(archive) // The offline builder supplies a private, SHA-256-verified copy.
	if err != nil {
		return err
	}
	h := sha512.New()
	_, err = io.Copy(h, file)
	file.Close()
	if err != nil {
		return err
	}
	if "sha512-"+base64.StdEncoding.EncodeToString(h.Sum(nil)) != integrity {
		return fmt.Errorf("compiler archive does not match the approved npm integrity pin")
	}
	temp, err := os.MkdirTemp("", "tuktuk-compiler-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	cmd := exec.Command("tar", "--no-same-owner", "--no-same-permissions", "-xzf", archive, "-C", temp)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("extract approved compiler: %w", err)
	}
	pkg := filepath.Join(temp, "package")
	if err := verifyTree(pkg, nativePin); err != nil {
		return err
	}
	return compileWeb(root, filepath.Join(pkg, "lib/tsc"))
}

func compileWeb(root, compiler string) error {
	compiler, err := filepath.Abs(compiler)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(root, dist)); err != nil {
		return err
	}
	cmd := exec.Command(compiler, "-p", compilerConfig)
	cmd.Dir, cmd.Stdout, cmd.Stderr = root, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("compile browser assets: %w", err)
	}
	cmd = exec.Command("cp", "--", "web/index.html", "web/styles.css", "web/mark.svg", dist+"/")
	cmd.Dir, cmd.Stderr = root, os.Stderr
	return cmd.Run()
}

func checkArtifact(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	binary, err := elf.NewFile(file)
	if err != nil {
		return fmt.Errorf("read build ELF: %w", err)
	}
	if binary.Class != elf.ELFCLASS64 || binary.Data != elf.ELFDATA2LSB ||
		binary.Machine != elf.EM_X86_64 || binary.Type != elf.ET_EXEC ||
		(binary.OSABI != elf.ELFOSABI_NONE && binary.OSABI != elf.ELFOSABI_LINUX) {
		return fmt.Errorf("expected a Linux amd64 executable")
	}
	for _, program := range binary.Progs {
		if program.Type == elf.PT_INTERP || program.Type == elf.PT_DYNAMIC {
			return fmt.Errorf("expected a statically linked TukTuk binary")
		}
	}
	info, err := buildinfo.Read(file)
	if err != nil {
		return fmt.Errorf("read Go build metadata: %w", err)
	}
	return checkBuildTarget(info)
}

func checkBuildTarget(info *buildinfo.BuildInfo) error {
	if info.Path != "tuktuk/cmd/tuktuk" || info.Main.Path != "tuktuk" {
		return fmt.Errorf("expected the TukTuk service executable")
	}
	for _, setting := range []debug.BuildSetting{
		{Key: "GOOS", Value: "linux"},
		{Key: "GOARCH", Value: "amd64"},
		{Key: "GOAMD64", Value: "v1"},
		{Key: "CGO_ENABLED", Value: "0"},
	} {
		if !slices.Contains(info.Settings, setting) {
			return fmt.Errorf("expected build metadata %s=%s", setting.Key, setting.Value)
		}
	}
	return nil
}
