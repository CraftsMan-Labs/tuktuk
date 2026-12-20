package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"tuktuk/internal/engine"
)

const storageUsage = "usage: tuktuk storage verify | compact DAYS | export RUN_ID OUTPUT_PATH | restore ARCHIVE SHA256"

// run holds the exclusive home lock throughout this command.
func storageCommand(root *os.Root, args []string) error {
	switch {
	case len(args) == 1 && args[0] == "verify":
		return engine.VerifyStorage(root)
	case len(args) == 2 && args[0] == "compact":
		days, err := strconv.ParseUint(args[1], 10, 31)
		if err != nil || days == 0 {
			return errors.New("compaction age must be a positive integer in days")
		}
		count, err := engine.CompactStorage(root, time.Now().UTC().AddDate(0, 0, -int(days)))
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(os.Stdout, "Compacted %d run(s)\n", count)
		return err
	case len(args) == 3 && args[0] == "export":
		abs, err := storageAbsolutePath(args[2])
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root.Name(), abs)
		if err != nil {
			return err
		}
		if rel != ".." && !strings.HasPrefix(rel, "../") {
			return errors.New("export destination must be outside the TukTuk home")
		}
		dir, name, err := openStorageParent(abs)
		if err != nil {
			return err
		}
		defer dir.Close()
		digest, err := engine.ExportStorage(root, args[1], dir, name)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(os.Stdout, "%x\n", digest)
		return err
	case len(args) == 3 && args[0] == "restore":
		var digest [sha256.Size]byte
		if len(args[2]) != hex.EncodedLen(len(digest)) {
			return errors.New("expected a 64-digit SHA-256 digest")
		}
		if _, err := hex.Decode(digest[:], []byte(args[2])); err != nil {
			return errors.New("expected a 64-digit SHA-256 digest")
		}
		abs, err := storageAbsolutePath(args[1])
		if err != nil {
			return err
		}
		archive, err := openStorageSource(abs)
		if err != nil {
			return err
		}
		defer archive.Close()
		id, err := engine.RestoreStorage(root, archive, digest)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(os.Stdout, id)
		return err
	default:
		return errors.New(storageUsage)
	}
}

func storageAbsolutePath(path string) (string, error) {
	if path == "" || strings.HasSuffix(path, "/") || filepath.Base(path) == "." {
		return "", errors.New("expected an archive file path")
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == ".." {
			return "", errors.New("archive file path must not contain '..'")
		}
	}
	return filepath.Abs(path)
}

// Resolve every directory component without following symlinks, anchored to
// open descriptors instead of checking paths that can be substituted later.
func openStorageParent(abs string) (*os.File, string, error) {
	parent, name := filepath.Split(abs)
	dir, err := os.Open("/")
	if err != nil {
		return nil, "", err
	}
	for part := range strings.SplitSeq(strings.Trim(parent, "/"), "/") {
		if part == "" {
			continue
		}
		fd, err := syscall.Openat(int(dir.Fd()), part, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
		dir.Close()
		if err != nil {
			return nil, "", &os.PathError{Op: "open archive directory", Path: parent, Err: err}
		}
		dir = os.NewFile(uintptr(fd), part)
	}
	return dir, name, nil
}

func openStorageSource(abs string) (*os.File, error) {
	dir, name, err := openStorageParent(abs)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	fd, err := syscall.Openat(int(dir.Fd()), name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open archive", Path: abs, Err: err}
	}
	f := os.NewFile(uintptr(fd), abs)
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if (info.Mode() != 0400 && info.Mode() != 0600) || stat.Nlink != 1 || stat.Uid != uint32(os.Geteuid()) {
		f.Close()
		return nil, errors.New("archive source must be a private regular file with one link, owned by the current user")
	}
	return f, nil
}
