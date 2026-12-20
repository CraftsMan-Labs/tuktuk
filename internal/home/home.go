// Package home confines application files to a private, symlink-free tree.
package home

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func Token(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func Open(path string) (*os.Root, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if abs == "/" {
		return nil, errors.New("refusing filesystem root as home")
	}
	top, err := os.OpenRoot("/")
	if err != nil {
		return nil, err
	}
	defer top.Close()
	name := strings.TrimPrefix(abs, "/")
	if err := Dir(top, name); err != nil {
		return nil, err
	}
	info, err := top.Lstat(name)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errors.New("TukTuk home must be owned by the current user with permissions 0700")
	}
	return top.OpenRoot(name)
}

func walk(root *os.Root, path string, create bool) error {
	if !fs.ValidPath(path) {
		return fs.ErrInvalid
	}
	prefix := ""
	for part := range strings.SplitSeq(path, "/") {
		prefix = filepath.Join(prefix, part)
		info, err := root.Lstat(prefix)
		if create && errors.Is(err, fs.ErrNotExist) {
			if err = root.Mkdir(prefix, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			info, err = root.Lstat(prefix)
		}
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 || ((create || prefix != path) && !info.IsDir()) {
			return fmt.Errorf("unsafe path: %s", prefix)
		}
	}
	return nil
}

func Dir(root *os.Root, path string) error   { return walk(root, path, true) }
func Check(root *os.Root, path string) error { return walk(root, path, false) }

func Read(root *os.Root, path string, limit int64) ([]byte, error) {
	if err := Check(root, path); err != nil {
		return nil, err
	}
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fs.ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, limit)
	}
	return data, err
}

// ReadPrivateConfig reads a bounded, private regular file at the home root.
func ReadPrivateConfig(root *os.Root, name string) ([]byte, error) {
	const limit = 64 << 10
	if name == "." || !fs.ValidPath(name) || strings.Contains(name, "/") {
		return nil, fs.ErrInvalid
	}
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	// Open relative to the directory descriptor to atomically refuse symlinks,
	// including links with targets inside the home.
	fd, err := syscall.Openat(int(dir.Fd()), name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC|syscall.O_NOCTTY, 0)
	dir.Close()
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if (info.Mode() != 0600 && info.Mode() != 0400) || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		return nil, fmt.Errorf("%s must be a private regular file owned by the current user with one link", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if len(data) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", name, limit)
	}
	return data, err
}

func Atomic(root *os.Root, path string, data []byte) error {
	return publish(root, path, data, true)
}

// Create publishes a complete private file only if the destination is absent.
func Create(root *os.Root, path string, data []byte) error {
	return publish(root, path, data, false)
}

func publish(root *os.Root, path string, data []byte, replace bool) error {
	if err := Check(root, path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	dir, err := root.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	tmp := ".tmp-" + Token(16)
	f, err := dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(tmp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if replace {
		err = dir.Rename(tmp, filepath.Base(path))
	} else if err = dir.Link(tmp, filepath.Base(path)); err == nil {
		// ReadPrivateConfig rejects files with more than one link.
		err = dir.Remove(tmp)
	}
	if err != nil {
		return err
	}
	d, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
