package workspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"
)

// O_PATH pins an inode without opening its content (notably, without opening
// a device or FIFO). The Linux syscall package does not define it.
const openPath = 0x200000

var (
	errStage     = errors.New("workspace is not a private staging directory")
	errStageFile = errors.New("workspace file is unavailable or unsafe")
	errFileSize  = errors.New("workspace file exceeds the size limit")
	errFileText  = errors.New("workspace file must be UTF-8 text")
	errReplace   = errors.New("workspace edit could not be saved")
	errEditSync  = errors.New("workspace edit was applied but could not be synced")
)

type stage struct {
	root  *os.File
	mount string
	uid   uint32
}

type stageFile struct {
	dir      *os.File
	closeDir bool
	name     string
	mount    string
	uid      uint32
}

func openStage(root *os.Root, id string) (stage, error) {
	if root == nil {
		return stage{}, errStage
	}
	home, err := root.OpenFile(".", os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return stage{}, errStage
	}
	defer home.Close()
	uid := uint32(os.Geteuid())
	mount := mountID(home)
	if !privateDir(home, uid) || mount == "" {
		return stage{}, errStage
	}
	workspaces, err := openPrivateDir(home, "workspaces", mount, uid)
	if err != nil {
		return stage{}, errStage
	}
	defer workspaces.Close()
	dir, err := openPrivateDir(workspaces, id, mount, uid)
	if err != nil {
		return stage{}, errStage
	}
	return stage{root: dir, mount: mount, uid: uid}, nil
}

// mountID distinguishes bind mounts even when the underlying devices match.
// The descriptor stays open while checking the kernel's mount identifier.
func mountID(f *os.File) string {
	info, err := os.ReadFile("/proc/self/fdinfo/" + strconv.FormatUint(uint64(f.Fd()), 10))
	if err != nil {
		return ""
	}
	for line := range bytes.SplitSeq(info, []byte{'\n'}) {
		if id, ok := bytes.CutPrefix(line, []byte("mnt_id:\t")); ok {
			return string(id)
		}
	}
	return ""
}

func privateDir(dir *os.File, uid uint32) bool {
	var stat syscall.Stat_t
	return syscall.Fstat(int(dir.Fd()), &stat) == nil && stat.Uid == uid && stat.Mode == syscall.S_IFDIR|0700
}

func openPrivateDir(parent *os.File, name, mount string, uid uint32) (*os.File, error) {
	// Consume exactly one component so even an intermediate symlink is
	// refused atomically, rather than checked in a separate lookup.
	fd, err := syscall.Openat(int(parent.Fd()), name, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, errStageFile
	}
	dir := os.NewFile(uintptr(fd), name)
	if !privateDir(dir, uid) || mountID(dir) != mount {
		dir.Close()
		return nil, errStageFile
	}
	return dir, nil
}

func (s stage) file(path string) (stageFile, error) {
	dir := s.root
	for {
		part, rest, more := strings.Cut(path, "/")
		if !more {
			return stageFile{dir: dir, closeDir: dir != s.root, name: part, mount: s.mount, uid: s.uid}, nil
		}
		next, err := openPrivateDir(dir, part, s.mount, s.uid)
		if dir != s.root {
			dir.Close()
		}
		if err != nil {
			return stageFile{}, errStageFile
		}
		dir = next
		path = rest
	}
}

func (s stage) read(ctx context.Context, path string, write bool) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, errCanceled
	}
	f, err := s.file(path)
	if err != nil {
		return nil, err
	}
	defer f.close()
	return f.read(ctx, write)
}

func (f stageFile) close() {
	if f.closeDir {
		f.dir.Close()
	}
}

func (f stageFile) check(file *os.File, write bool) error {
	var stat syscall.Stat_t
	if syscall.Fstat(int(file.Fd()), &stat) != nil || stat.Uid != f.uid || stat.Nlink != 1 ||
		(stat.Mode != syscall.S_IFREG|0600 && (write || stat.Mode != syscall.S_IFREG|0400)) {
		return errStageFile
	}
	if stat.Size > maxFileBytes {
		return errFileSize
	}
	return nil
}

// pin validates the named regular file without opening its contents.
func (f stageFile) pin(write bool) (*os.File, error) {
	fd, err := syscall.Openat(int(f.dir.Fd()), f.name, openPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, errStageFile
	}
	pinned := os.NewFile(uintptr(fd), f.name)
	if err := f.check(pinned, write); err != nil {
		pinned.Close()
		return nil, err
	}
	if mountID(pinned) != f.mount {
		pinned.Close()
		return nil, errStageFile
	}
	return pinned, nil
}

func (f stageFile) read(ctx context.Context, write bool) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, errCanceled
	}
	pinned, err := f.pin(write)
	if err != nil {
		return nil, err
	}
	defer pinned.Close()
	// Reopen the pinned, already-validated inode without looking up the staged
	// name a second time. A substituted link or special file cannot be opened.
	file, err := os.Open("/proc/self/fd/" + strconv.FormatUint(uint64(pinned.Fd()), 10))
	if err != nil {
		return nil, errStageFile
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return nil, errStageFile
	}
	if ctx.Err() != nil {
		return nil, errCanceled
	}
	if len(data) > maxFileBytes {
		return nil, errFileSize
	}
	if !utf8.Valid(data) || !textControlsOK(data) {
		return nil, errFileText
	}
	return data, nil
}

func (f stageFile) replace(ctx context.Context, prefix []byte, replacement string, suffix []byte) error {
	if ctx.Err() != nil {
		return errCanceled
	}
	dir := int(f.dir.Fd())
	name := ".edit-" + rand.Text()
	fd, err := syscall.Openat(dir, name, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return errReplace
	}
	published := false
	defer func() {
		if !published {
			syscall.Unlinkat(dir, name)
		}
	}()
	tmp := os.NewFile(uintptr(fd), name)
	// Set the final mode explicitly; a restrictive umask may have removed
	// owner bits from the newly created file.
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(prefix)
	}
	if err == nil {
		_, err = tmp.WriteString(replacement)
	}
	if err == nil {
		_, err = tmp.Write(suffix)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return errReplace
	}
	if ctx.Err() != nil {
		return errCanceled
	}
	if err := syscall.Renameat(dir, name, dir, f.name); err != nil {
		return errReplace
	}
	published = true
	if err := f.dir.Sync(); err != nil {
		return errEditSync
	}
	return nil
}
