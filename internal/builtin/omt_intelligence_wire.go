package builtin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const omtIntelFrameLimit = 512 << 10

var errOmtIntelProtocol = errors.New("helper protocol failed or exceeded its limits")

type omtIntelWire struct {
	ctx context.Context
	stop context.CancelFunc
	stdin *os.File
	exited chan struct{}
	frames chan []byte
	sendMu sync.Mutex
}

func omtIntelSystem(name string) (string, error) {
	for _, dir := range []string{"/usr/bin", "/bin"} {
		if path, err := omtIntelTrust(filepath.Join(dir, name), true, true); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("install a trusted system %s to use isolated helpers", name)
}

// The only host programs invoked are administrator-installed prlimit and bwrap.
// A supplied helper/target exists only inside bwrap, on explicitly mounted inputs.
func omtIntelCommand(ctx context.Context, profile omtIntelProfile, snapshot string) (*exec.Cmd, error) {
	if os.Geteuid() == 0 {
		return nil, errors.New("isolated helpers require an unprivileged TukTuk server")
	}
	bwrap, err := omtIntelSystem("bwrap")
	if err != nil {
		return nil, err
	}
	prlimit, err := omtIntelSystem("prlimit")
	if err != nil {
		return nil, err
	}
	executable, err := omtIntelTrust(profile.Executable, true, false)
	if err != nil {
		return nil, errors.New("helper executable or an ancestor is missing or not trusted")
	}
	args := []string{
		"--as=2147483648:2147483648", "--cpu=45:45", "--fsize=67108864:67108864",
		"--nofile=256:256", "--nproc=256:256", "--core=0:0", "--", bwrap,
		"--unshare-all", "--disable-userns", "--cap-drop", "ALL", "--die-with-parent", "--new-session", "--hostname", "tuktuk-helper",
		"--clearenv", "--proc", "/proc", "--dev", "/dev", "--size", "134217728", "--tmpfs", "/tmp",
		"--dir", "/tmp/home", "--setenv", "HOME", "/tmp/home", "--setenv", "TMPDIR", "/tmp",
		"--setenv", "PATH", "/tool/bin:/usr/local/go/bin:/usr/bin:/bin", "--setenv", "LANG", "C.UTF-8",
		"--setenv", "GOTOOLCHAIN", "local", "--setenv", "GOPROXY", "off", "--setenv", "GOSUMDB", "off",
		"--setenv", "GOTELEMETRY", "off", "--setenv", "PYTHONDONTWRITEBYTECODE", "1",
		"--setenv", "GOMAXPROCS", "4",
		"--ro-bind", snapshot, omtIntelWorkspace, "--chdir", omtIntelWorkspace,
	}
	inside := ""
	for _, target := range profile.Runtime {
		source, err := omtIntelTrust(target, false, true)
		if err != nil {
			return nil, fmt.Errorf("runtime path %q is missing or not trusted", target)
		}
		args = append(args, "--ro-bind", source, target)
		if executable == source || strings.HasPrefix(executable, source+"/") {
			inside = target + strings.TrimPrefix(executable, source)
		}
	}
	if inside == "" {
		inside = "/tool/bin/" + filepath.Base(executable)
		args = append(args, "--ro-bind", executable, inside)
	}
	args = append(args, "--remount-ro", "/", "--", inside)
	args = append(args, profile.Args...)
	cmd := exec.CommandContext(ctx, prlimit, args...)
	cmd.Env = []string{}
	cmd.Dir = "/"
	return cmd, nil
}

// Ownership of the snapshot transfers to the process on entry, including failures.
func omtIntelStart(parent context.Context, profile omtIntelProfile, snapshot string, lifetime time.Duration, budget int) (*omtIntelWire, error) {
	ctx, cancel := context.WithTimeout(parent, lifetime)
	start := false
	defer func() {
		if !start {
			cancel()
			os.RemoveAll(snapshot)
		}
	}()
	cmd, err := omtIntelCommand(ctx, profile, snapshot)
	if err != nil {
		return nil, err
	}
	childIn, stdin, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer childIn.Close()
	stdout, childOut, err := os.Pipe()
	if err != nil {
		stdin.Close()
		return nil, err
	}
	defer childOut.Close()
	cmd.Stdin, cmd.Stdout = childIn, childOut
	if err := cmd.Start(); err != nil {
		stdin.Close()
		stdout.Close()
		return nil, errors.New("could not start the isolated helper")
	}
	start = true
	w := &omtIntelWire{ctx: ctx, stop: cancel, stdin: stdin, frames: make(chan []byte, 8), exited: make(chan struct{})}
	context.AfterFunc(ctx, func() { stdin.Close(); stdout.Close() })
	go func() {
		// bwrap's PID namespace has its own init. Its parent-death handling and
		// namespace teardown also terminate processes beyond the adapter itself.
		cmd.Wait()
		stdin.Close()
		os.RemoveAll(snapshot)
		close(w.exited)
	}()
	go w.read(stdout, budget)
	return w, nil
}

func (w *omtIntelWire) read(stdout *os.File, budget int) {
	defer close(w.frames)
	defer stdout.Close()
	reader := bufio.NewReaderSize(stdout, 4096)
	for budget > 0 {
		frame, err := omtIntelReadFrame(reader, &budget)
		if err != nil {
			break
		}
		select {
		case w.frames <- frame:
		case <-w.ctx.Done():
			return
		}
	}
}

func omtIntelReadFrame(reader *bufio.Reader, budget *int) ([]byte, error) {
	length, headers := -1, 0
	for {
		line, err := reader.ReadSlice('\n')
		if err != nil || len(line) < 2 || line[len(line)-2] != '\r' {
			return nil, errOmtIntelProtocol
		}
		headers += len(line)
		if headers > 4096 || headers > *budget {
			return nil, errOmtIntelProtocol
		}
		if len(line) == 2 {
			break
		}
		name, value, ok := strings.Cut(string(line[:len(line)-2]), ":")
		if !ok {
			return nil, errOmtIntelProtocol
		}
		if strings.EqualFold(name, "Content-Length") {
			if length != -1 {
				return nil, errOmtIntelProtocol
			}
			length, err = strconv.Atoi(strings.TrimSpace(value))
			if err != nil || length < 1 || length > omtIntelFrameLimit {
				return nil, errOmtIntelProtocol
			}
		}
	}
	if length <= 0 || length > *budget-headers {
		return nil, errOmtIntelProtocol
	}
	frame := make([]byte, length)
	if _, err := io.ReadFull(reader, frame); err != nil || !utf8.Valid(frame) {
		return nil, errOmtIntelProtocol
	}
	*budget -= headers + length
	return frame, nil
}

func (w *omtIntelWire) send(ctx context.Context, msg any) error {
	data, err := json.Marshal(msg)
	if err != nil || len(data) > 2<<20 {
		return errOmtIntelProtocol
	}
	w.sendMu.Lock()
	defer w.sendMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := w.ctx.Err(); err != nil {
		return err
	}
	deadline := time.Now().Add(2 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := w.stdin.SetWriteDeadline(deadline); err != nil {
		return errOmtIntelProtocol
	}
	if _, err := fmt.Fprintf(w.stdin, "Content-Length: %d\r\n\r\n", len(data)); err != nil {
		return errOmtIntelProtocol
	}
	if _, err := w.stdin.Write(data); err != nil {
		return errOmtIntelProtocol
	}
	return nil
}

// Helper output is untrusted display text; strip terminal escapes and directional
// formatting, and bound individual fields before including them in a page.
func omtIntelText(s string, limit int, multiline bool) string {
	var out strings.Builder
	remaining := limit
	for _, r := range s {
		if (r == '\n' && !multiline) || r == '\r' || r == '\t' {
			r = ' '
		}
		if r != '\n' && !unicode.IsPrint(r) {
			continue
		}
		size := utf8.RuneLen(r)
		if size > remaining {
			out.WriteString("…")
			break
		}
		remaining -= size
		out.WriteRune(r)
	}
	return out.String()
}

const omtIntelSandboxHelp = "Requires an unprivileged TukTuk server, system Bubblewrap with user namespaces, and util-linux prlimit. Helpers see a read-only snapshot of listed files, explicitly listed trusted system runtime paths, and bounded scratch space; no host home, inherited environment, or external network. Mount only administrator-installed runtime paths, not sockets, mutable data, or credentials. There is no unsandboxed fallback."
