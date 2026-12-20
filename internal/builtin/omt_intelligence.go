package builtin

import (
	"context"
	"crypto/sha256"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"tuktuk/internal/home"
)

const (
	omtIntelWorkspace = "/workspace"
	omtIntelFileLimit = 64 << 20
	omtIntelTotalLimit = 128 << 20
	omtIntelTextLimit = 256 << 10
)

var omtIntelID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// This configuration is operator-owned, never discovered in a project or supplied by a request.
type omtIntelProfile struct {
	ID string `json:"id"`
	Root string `json:"root"`
	Files []string `json:"files"`
	Executable string `json:"executable"`
	Args []string `json:"args,omitempty"`
	Runtime []string `json:"runtime,omitempty"`
	Language string `json:"language,omitempty"`
	Program string `json:"program,omitempty"`
	ProgramArgs []string `json:"programArgs,omitempty"`
}

type omtIntelConfig struct {
	Profiles []omtIntelProfile `json:"profiles"`
	revision string
}

func omtIntelReadConfig(root *os.Root, mode string) (omtIntelConfig, error) {
	filename := "omt-" + mode + ".json"
	data, err := home.ReadPrivateConfig(root, filename)
	if errors.Is(err, fs.ErrNotExist) {
		return omtIntelConfig{}, nil
	}
	var cfg omtIntelConfig
	if err != nil || json.Unmarshal(data, &cfg, json.RejectUnknownMembers(true)) != nil || len(cfg.Profiles) > 12 {
		return cfg, fmt.Errorf("%s must be valid, private owner configuration (0600 or 0400)", filename)
	}
	ids := make(map[string]bool, len(cfg.Profiles))
	for _, profile := range cfg.Profiles {
		if !profile.valid(mode) || ids[profile.ID] {
			return cfg, fmt.Errorf("invalid or duplicate profile in %s", filename)
		}
		ids[profile.ID] = true
	}
	cfg.revision = fmt.Sprintf("%x", sha256.Sum256(data))
	return cfg, nil
}

func (c omtIntelConfig) key(id string) string { return c.revision + ":" + id }

func (c omtIntelConfig) profile(key string) (omtIntelProfile, bool) {
	for _, p := range c.Profiles {
		if key == c.key(p.ID) {
			return p, true
		}
	}
	return omtIntelProfile{}, false
}

func (p omtIntelProfile) hasFile(name string) bool {
	for _, approved := range p.Files {
		if name == approved {
			return true
		}
	}
	return false
}

func (p omtIntelProfile) valid(mode string) bool {
	if !omtIntelID.MatchString(p.ID) || !omtIntelAbsolute(p.Root) || p.Root == "/" || !omtIntelAbsolute(p.Executable) ||
		len(p.Files) == 0 || len(p.Files) > 128 || !omtIntelArgs(p.Args) || len(p.Runtime) > 24 {
		return false
	}
	files := make(map[string]bool, len(p.Files))
	for _, name := range p.Files {
		if name == "." || len(name) > 384 || !fs.ValidPath(name) || strings.ContainsAny(name, "\\|\r\n\x00") || files[name] {
			return false
		}
		files[name] = true
	}
	for name := range files {
		for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
			if files[dir] {
				return false
			}
		}
	}
	runtime := make(map[string]bool, len(p.Runtime))
	for _, path := range p.Runtime {
		if !omtIntelAbsolute(path) || !omtIntelRuntimePath(path) || runtime[path] {
			return false
		}
		runtime[path] = true
	}
	for path := range runtime {
		for dir := filepath.Dir(path); dir != "/"; dir = filepath.Dir(dir) {
			if runtime[dir] {
				return false
			}
		}
	}
	if mode == "lsp" {
		return omtIntelID.MatchString(p.Language) && p.Program == "" && len(p.ProgramArgs) == 0
	}
	return p.Language == "" && files[p.Program] && omtIntelArgs(p.ProgramArgs)
}

func omtIntelAbsolute(path string) bool {
	return len(path) <= 1024 && filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsAny(path, "\r\n\x00")
}

func omtIntelRuntimePath(path string) bool {
	for _, prefix := range []string{"/usr/", "/lib/", "/lib64/", "/bin/", "/opt/"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func omtIntelArgs(args []string) bool {
	if len(args) > 24 {
		return false
	}
	for _, arg := range args {
		if len(arg) > 1024 || strings.ContainsRune(arg, 0) {
			return false
		}
	}
	return true
}

// Open every component relative to a pinned directory. Refusing intermediate
// links prevents a renamed project directory from redirecting an approved read.
func omtIntelOpenAt(root *os.File, name string, expectDir bool) (*os.File, error) {
	if name == "." || !fs.ValidPath(name) {
		return nil, fs.ErrInvalid
	}
	dir := root
	for remaining := name; ; {
		part, tail, more := strings.Cut(remaining, "/")
		flags := syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC | syscall.O_NONBLOCK | syscall.O_NOCTTY
		if more || expectDir {
			flags |= syscall.O_DIRECTORY
		}
		if !more && !expectDir {
			const oPath = 0x200000 // Linux O_PATH: no I/O or device open before fstat.
			flags = oPath | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
		}
		fd, err := syscall.Openat(int(dir.Fd()), part, flags, 0)
		if dir != root {
			dir.Close()
		}
		if err != nil {
			return nil, err
		}
		file := os.NewFile(uintptr(fd), part)
		if more {
			dir, remaining = file, tail
			continue
		}
		return file, nil
	}
}

func omtIntelProject(path string) (*os.File, error) {
	root, err := os.Open("/")
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return omtIntelOpenAt(root, strings.TrimPrefix(path, "/"), true)
}

func omtIntelSource(root *os.File, name string) (*os.File, int64, error) {
	file, err := omtIntelOpenAt(root, name, false)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, 0, fs.ErrInvalid
	}
	// Reopen the pinned regular inode, not its potentially replaced pathname.
	read, err := os.Open("/proc/self/fd/" + strconv.FormatUint(uint64(file.Fd()), 10))
	return read, info.Size(), err
}

func omtIntelSnapshot(ctx context.Context, p omtIntelProfile) (string, error) {
	root, err := omtIntelProject(p.Root)
	if err != nil {
		return "", errors.New("cannot open the approved project root")
	}
	defer root.Close()
	dir, err := os.MkdirTemp("/tmp", "tuktuk-intelligence-")
	if err != nil {
		return "", errors.New("cannot create an isolated project snapshot")
	}
	good := false
	defer func() {
		if !good {
			os.RemoveAll(dir)
		}
	}()
	budget := int64(omtIntelTotalLimit)
	for _, name := range p.Files {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := omtIntelCopy(root, dir, name, name == p.Program, min(budget, omtIntelFileLimit))
		if err != nil {
			return "", fmt.Errorf("cannot snapshot %q: expected a single-link regular file within the size limit", name)
		}
		budget -= n
	}
	good = true
	return dir, nil
}

func omtIntelCopy(root *os.File, dest, name string, executable bool, limit int64) (int64, error) {
	file, size, err := omtIntelSource(root, name)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	if size > limit {
		return 0, fs.ErrInvalid
	}
	path := filepath.Join(dest, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return 0, err
	}
	mode := fs.FileMode(0600)
	if executable {
		mode = 0700
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, io.LimitReader(file, limit+1))
	if n > limit {
		err = fs.ErrInvalid
	}
	return n, errors.Join(err, out.Close())
}

func omtIntelTrust(path string, executable, system bool) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved == "/" || (system && !omtIntelRuntimePath(resolved)) {
		return "", fs.ErrPermission
	}
	paths := []string{resolved}
	if path != resolved {
		paths = append(paths, path)
	}
	for _, candidate := range paths {
		for name := candidate; name != "/"; name = filepath.Dir(name) {
			info, err := os.Lstat(name)
			if err != nil {
				return "", fs.ErrPermission
			}
			uid := info.Sys().(*syscall.Stat_t).Uid
			if uid != 0 && (system || uid != uint32(os.Geteuid())) {
				return "", fs.ErrPermission
			}
			if candidate != resolved && info.Mode()&fs.ModeSymlink != 0 {
				continue // Both the lexical ancestors and the resolved target are checked.
			}
			if info.Mode().Perm()&0022 != 0 || info.Mode()&(fs.ModeSetuid|fs.ModeSetgid) != 0 {
				return "", fs.ErrPermission
			}
			switch {
			case name != candidate:
				if !info.IsDir() {
					return "", fs.ErrPermission
				}
			case executable:
				if !info.Mode().IsRegular() || info.Mode().Perm()&0100 == 0 {
					return "", fs.ErrPermission
				}
			default:
				if !info.Mode().IsRegular() && !info.IsDir() {
					return "", fs.ErrPermission
				}
			}
		}
	}
	return resolved, nil
}

// Use pointer identity so separate managers/homes never share helpers or grants.
type omtIntelAccess struct {
	mu sync.Mutex
	homes map[*os.Root]*omtIntelGrant
}

type omtIntelGrant struct {
	ctx context.Context
	cancel context.CancelFunc
	mu sync.Mutex
	approval *omtDebugApproval
	busy bool
	debug *omtDebugSession
}

func (a *omtIntelAccess) set(host Host, enabled bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if prev := a.homes[host.Root]; prev != nil {
		prev.cancel()
		delete(a.homes, host.Root)
	}
	if enabled {
		ctx, cancel := context.WithCancel(context.Background())
		if a.homes == nil {
			a.homes = make(map[*os.Root]*omtIntelGrant)
		}
		a.homes[host.Root] = &omtIntelGrant{ctx: ctx, cancel: cancel}
	}
}

func (a *omtIntelAccess) get(host Host) (*omtIntelGrant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	grant := a.homes[host.Root]
	if grant == nil {
		return nil, ErrDisabled
	}
	return grant, nil
}
