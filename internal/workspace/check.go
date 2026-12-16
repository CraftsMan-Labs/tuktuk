package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	checkTimeout      = 2 * time.Second
	maxCheckPathBytes = 4095 // Linux PATH_MAX, excluding the terminating NUL.
	maxCheckArgs      = 32
	maxCheckArgBytes  = 4096
)

var errUnsafeCheckMode = errors.New("check executable must not be set-ID or group/world-writable")

// Check identifies a trusted, host-installed ELF executable and its fixed arguments.
// The administrator must keep the executable and its runtime dependencies immutable to untrusted users.
type Check struct {
	Path   string   `json:"path"`
	Args   []string `json:"args"`
	SHA256 string   `json:"sha256"`
}

func (c Check) Valid() bool {
	if len(c.Path) > maxCheckPathBytes || len(c.Args) > maxCheckArgs || len(c.SHA256) != sha256.Size*2 {
		return false
	}
	if !filepath.IsAbs(c.Path) || c.Path == "/" || filepath.Clean(c.Path) != c.Path || strings.ContainsRune(c.Path, 0) {
		return false
	}
	for i := range len(c.SHA256) {
		digit := c.SHA256[i]
		if (digit < '0' || digit > '9') && (digit < 'a' || digit > 'f') {
			return false
		}
	}
	remaining := maxCheckArgBytes
	for _, arg := range c.Args {
		remaining -= len(arg)
		if remaining < 0 || strings.ContainsRune(arg, 0) {
			return false
		}
	}
	return true
}

// Run supplies only the approved bytes to the pinned executable, without collecting its output.
func (c Check) Run(ctx context.Context, data []byte) (string, error) {
	if !c.Valid() {
		return "", errors.New("invalid check configuration")
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", err
	}

	executable, err := os.OpenFile(c.Path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", errors.New("cannot open check executable")
	}
	defer executable.Close()
	info, err := executable.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("check executable must be a regular file")
	}
	if info.Mode()&(os.ModeSetuid|os.ModeSetgid|0o022) != 0 {
		return "", errUnsafeCheckMode
	}
	var magic [4]byte
	if _, err := executable.ReadAt(magic[:], 0); err != nil || string(magic[:]) != "\x7fELF" {
		return "", errors.New("check executable must be ELF")
	}
	hash := sha256.New()
	_, err = io.Copy(hash, checkReader{ctx, executable})
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", errors.New("cannot hash check executable")
	}
	var sum [sha256.Size]byte
	var digest [sha256.Size * 2]byte
	hex.Encode(digest[:], hash.Sum(sum[:0]))
	if string(digest[:]) != c.SHA256 {
		return "", errors.New("check executable digest mismatch")
	}

	// Execute the descriptor just verified, not another lookup of the configured path.
	cmd := exec.Command("/proc/self/fd/3", c.Args...)
	cmd.Args[0] = c.Path
	cmd.ExtraFiles = []*os.File{executable}
	cmd.Env = []string{}
	cmd.Dir = "/"
	cmd.Stdin = bytes.NewReader(data)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 100 * time.Millisecond
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", errors.New("cannot start check executable")
	}
	return finishCheck(ctx, cmd)
}

type checkReader struct {
	ctx context.Context
	io.Reader
}

func (r checkReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func finishCheck(ctx context.Context, cmd *exec.Cmd) (string, error) {
	pid := cmd.Process.Pid
	exited := make(chan error, 1)
	go func() { exited <- awaitCheckExit(pid) }()

	var waitErr, killErr error
	select {
	case waitErr = <-exited:
		if waitErr == nil {
			killErr = syscall.Kill(-pid, syscall.SIGKILL)
		} else {
			_ = cmd.Process.Kill()
		}
	case <-ctx.Done():
		killErr = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Process.Kill()
		waitErr = <-exited
	}
	err := cmd.Wait()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if waitErr != nil || (killErr != nil && killErr != syscall.ESRCH) {
		return "", errors.New("cannot clean up check process group")
	}
	if err == nil {
		return "check passed", nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return "check failed", nil
	}
	return "", errors.New("cannot finish check executable")
}

// Keep the leader unreaped until after signaling the group, so its PID cannot
// be reused as the ID of an unrelated process group between waiting and killing.
func awaitCheckExit(pid int) error {
	const pPID = 1 // Linux waitid ID type P_PID.
	// The raw Linux syscall accepts a null siginfo pointer; Cmd.Wait reads the status later.
	for {
		_, _, errno := syscall.Syscall6(syscall.SYS_WAITID, pPID, uintptr(pid), 0, syscall.WEXITED|syscall.WNOWAIT, 0, 0)
		switch errno {
		case 0:
			return nil
		case syscall.EINTR:
			continue
		default:
			return errno
		}
	}
}
