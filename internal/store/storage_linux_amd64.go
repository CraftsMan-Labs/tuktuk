package store

import (
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"tuktuk/internal/home"
)

// Compact replaces an old, semantically verified terminal run's live journal.
// The caller holds the exclusive home lock and decides terminal eligibility.
func (j Journal) Compact(root *os.Root, id string, before time.Time) (bool, error) {
	if !runID.MatchString(id) || j.Len() == 0 {
		return false, fs.ErrInvalid
	}
	if j.Compacted() || j.DiskBytes() > maxArchiveRaw {
		return false, nil
	}
	path := journalPath(id)
	if err := home.Check(root, path); err != nil {
		return false, err
	}
	live, err := openJournal(root, path, os.O_RDONLY)
	if err != nil {
		return false, err
	}
	defer live.Close()
	info, err := live.Stat()
	if err != nil || !info.ModTime().Before(before) {
		return false, err
	}
	entries, err := fs.ReadDir(root.FS(), "runs/"+id)
	if err != nil {
		return false, err
	}
	if len(entries) != 1 || entries[0].Name() != journalName {
		return false, errors.New("run directory contains unrelated data; cannot compact")
	}
	stage, file, err := stageArchive(root)
	if err != nil {
		return false, err
	}
	var exchanged bool
	defer func() {
		if !exchanged {
			discardStage(root, stage)
		}
	}()
	defer file.Close()
	digest, err := j.encodeArchive(file, id, live)
	if err != nil {
		return false, err
	}
	staged, err := file.Stat()
	if err != nil {
		return false, err
	}
	if staged.Size()+int64(len(legacyGuard)) >= info.Size() {
		return false, nil
	}
	if _, err := verifyArchive(file, id, j.offset(j.Len()), digest); err != nil {
		return false, err
	}
	if err := syncStage(root, stage, file); err != nil {
		return false, err
	}
	exchanged, err = publishRun(root, stage, id, renameExchange)
	if err != nil {
		return exchanged, err
	}
	// The original remains at stage/events.jsonl until both rename parents
	// are durable. A sync failure leaves that complete backup untouched.
	if err := root.Remove(stage + "/" + journalName); err != nil {
		return true, err
	}
	if err := root.Remove(stage); err != nil {
		return true, err
	}
	return true, syncDir(root, ".", (*os.File).Sync)
}

// ExportArchive publishes only journal bytes, never any home configuration.
// The destination directory is an already opened, operator-selected directory.
func (j Journal) ExportArchive(root *os.Root, id string, dest *os.File, name string) ([sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	if !runID.MatchString(id) || j.Len() == 0 || !fs.ValidPath(name) || name == "." || strings.Contains(name, "/") {
		return zero, fs.ErrInvalid
	}
	info, err := dest.Stat()
	if err != nil {
		return zero, err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return zero, errors.New("export directory must be owned by the current user and not writable by others")
	}
	tmp := ".tuktuk-export-" + home.Token(16)
	fd, err := syscall.Openat(int(dest.Fd()), tmp, syscall.O_CREAT|syscall.O_EXCL|syscall.O_RDWR|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return zero, err
	}
	defer syscall.Unlinkat(int(dest.Fd()), tmp)
	file := os.NewFile(uintptr(fd), tmp)
	defer file.Close()
	if err := regular(file, -1); err != nil {
		return zero, err
	}
	digest, err := j.copyArchive(root, id, file)
	if err != nil {
		return zero, err
	}
	idx, err := verifyArchive(file, id, j.offset(j.Len()), digest)
	if err != nil {
		return zero, err
	}
	h := sha256.New()
	if _, err := io.CopyN(h, io.NewSectionReader(file, 0, idx.size), idx.size); err != nil {
		return zero, err
	}
	if err := file.Sync(); err != nil {
		return zero, err
	}
	if err := file.Close(); err != nil {
		return zero, err
	}
	if err := renameAt(dest, tmp, dest, name, renameNoReplace); err != nil {
		return zero, err
	}
	return hashSum(h), dest.Sync()
}

func (j Journal) copyArchive(root *os.Root, id string, file *os.File) ([sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	if j.archive != nil {
		f, err := openArchive(root, archivePath(id))
		if err != nil {
			return zero, err
		}
		defer f.Close()
		if err := regular(f, j.archive.size); err != nil {
			return zero, err
		}
		_, err = io.CopyN(file, f, j.archive.size)
		return j.archive.digest, err
	}
	path := journalPath(id)
	if err := home.Check(root, path); err != nil {
		return zero, err
	}
	f, err := openJournal(root, path, os.O_RDONLY)
	if err != nil {
		return zero, err
	}
	defer f.Close()
	return j.encodeArchive(file, id, f)
}

// RestoreArchive copies a bounded transfer, checks the independently supplied
// digest, and lets the engine validate the replay and admit its disk use before
// publishing the whole run directory without replacing any existing entry.
func RestoreArchive(root *os.Root, source io.Reader, expected [sha256.Size]byte, replay func(string, *Journal, Event) error, admit func(string, int64) error) (string, error) {
	stage, file, err := stageArchive(root)
	if err != nil {
		return "", err
	}
	defer discardStage(root, stage)
	defer file.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, h), io.LimitReader(source, maxArchivePacked+1))
	if err != nil {
		return "", err
	}
	if n > maxArchivePacked {
		return "", errors.New("archive exceeds transfer limit")
	}
	if hashSum(h) != expected {
		return "", errors.New("archive SHA-256 does not match the supplied digest")
	}
	var j Journal
	if err := j.recoverArchive(file, "", replay); err != nil {
		return "", err
	}
	id := j.archive.id
	if err := admit(id, j.DiskBytes()); err != nil {
		return "", err
	}
	if err := home.Dir(root, "runs"); err != nil {
		return "", err
	}
	if err := syncStage(root, stage, file); err != nil {
		return "", err
	}
	_, err = publishRun(root, stage, id, renameNoReplace)
	return id, err
}

func stageArchive(root *os.Root) (string, *os.File, error) {
	stage := ".tuktuk-storage-" + home.Token(16)
	if err := root.Mkdir(stage, 0700); err != nil {
		return "", nil, err
	}
	f, err := root.OpenFile(stage+"/"+archiveName, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		discardStage(root, stage)
		return "", nil, err
	}
	return stage, f, nil
}

func discardStage(root *os.Root, stage string) {
	root.Remove(stage + "/" + archiveName)
	root.Remove(stage + "/" + journalName)
	root.Remove(stage)
}

func syncStage(root *os.Root, stage string, file *os.File) error {
	if err := regular(file, -1); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	guard, err := root.OpenFile(stage+"/"+journalName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := guard.WriteString(legacyGuard)
	if err := errors.Join(writeErr, regular(guard, int64(len(legacyGuard))), guard.Sync(), guard.Close()); err != nil {
		return err
	}
	for _, path := range []string{stage, "."} {
		if err := syncDir(root, path, (*os.File).Sync); err != nil {
			return err
		}
	}
	return nil
}

func publishRun(root *os.Root, stage, id string, flags uintptr) (bool, error) {
	from, err := root.Open(".")
	if err != nil {
		return false, err
	}
	defer from.Close()
	to, err := root.OpenFile("runs", os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false, err
	}
	defer to.Close()
	if err := renameAt(from, stage, to, id, flags); err != nil {
		return false, err
	}
	return true, errors.Join(to.Sync(), from.Sync())
}

const (
	sysRenameat2    = 316 // Linux x86-64
	renameNoReplace = 1
	renameExchange  = 2
)

func renameAt(from *os.File, old string, to *os.File, name string, flags uintptr) error {
	p, err := syscall.BytePtrFromString(old)
	if err != nil {
		return err
	}
	q, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall6(sysRenameat2, from.Fd(), uintptr(unsafe.Pointer(p)), to.Fd(), uintptr(unsafe.Pointer(q)), flags, 0)
	runtime.KeepAlive(from)
	runtime.KeepAlive(to)
	if errno != 0 {
		return &os.LinkError{Op: "publish", Old: old, New: name, Err: errno}
	}
	return nil
}
