// Command probe checks the systemd sandbox with synthetic files and loopback sockets.
package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	timeout = 15 * time.Second
	reply   = "TukTuk sandbox probe\n"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	switch {
	case len(args) == 2 && args[0] == "serve":
		return serve(args[1])
	case len(args) == 2 && args[0] == "client":
		return receive(args[1])
	case len(args) == 5 && args[0] == "check":
		self, err := os.Executable()
		if err != nil {
			return err
		}
		cmd := exec.Command(self, "child", args[1], args[2], args[3], args[4])
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("sandbox descendant: %w", err)
		}
		return serve(filepath.Join(os.Getenv("TUKTUK_HOME"), "probe-address"))
	case len(args) == 5 && args[0] == "child":
		return check(args[1], args[2], args[3], args[4])
	default:
		return errors.New("usage: probe serve ADDRFILE | client ADDR | check HOSTNS HOSTADDR WRITETARGET HOSTTEMP")
	}
}

func listen() (*net.TCPListener, error) {
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, err
	}
	if err := l.SetDeadline(time.Now().Add(timeout)); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

func serve(addressFile string) error {
	l, err := listen()
	if err != nil {
		return err
	}
	defer l.Close()
	// Publish only after listen succeeds and never expose a partially written address.
	ready := addressFile + ".tmp"
	if err := os.WriteFile(ready, []byte(l.Addr().String()+"\n"), 0600); err != nil {
		return err
	}
	defer os.Remove(ready)
	if err := os.Rename(ready, addressFile); err != nil {
		return err
	}
	c, err := l.AcceptTCP()
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	_, err = io.WriteString(c, reply)
	return err
}

func receive(address string) error {
	c, err := dial(address)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	got := make([]byte, len(reply))
	if _, err := io.ReadFull(c, got); err != nil {
		return err
	}
	if string(got) != reply {
		return errors.New("unexpected probe reply")
	}
	return nil
}

func dial(address string) (net.Conn, error) {
	// Never let probe input generate non-loopback traffic or a DNS lookup.
	addr, err := netip.ParseAddrPort(address)
	if err != nil || addr.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) || addr.Port() == 0 {
		return nil, errors.New("expected a numeric 127.0.0.1 probe address")
	}
	return net.DialTimeout("tcp4", address, time.Second)
}

func check(hostNS, hostAddr, writeTarget, hostTemp string) error {
	profile := os.Getenv("TUKTUK_PROFILE")
	if profile != "restricted" && profile != "air-gapped" {
		return fmt.Errorf("unexpected profile %q", profile)
	}
	if err := checkProcess(hostNS); err != nil {
		return err
	}
	if err := checkFiles(writeTarget, hostTemp); err != nil {
		return err
	}
	dialErr := syscall.ECONNREFUSED
	if profile == "air-gapped" {
		dialErr = syscall.EPERM
	}
	if err := rejectDial(hostAddr, dialErr); err != nil {
		return err
	}
	l, err := listen()
	if err != nil {
		return err
	}
	defer l.Close()
	if profile == "restricted" {
		c, err := dial(l.Addr().String())
		if err != nil {
			return fmt.Errorf("restricted namespace-local TCP should work: %w", err)
		}
		return c.Close()
	}
	if err := rejectDial(l.Addr().String(), syscall.EPERM); err != nil {
		return err
	}
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	addr := &syscall.SockaddrInet4{Port: l.Addr().(*net.TCPAddr).Port, Addr: [4]byte{127, 0, 0, 1}}
	return wantErr("air-gapped UDP send", syscall.Sendto(fd, []byte("probe"), 0, addr), syscall.EPERM)
}

func rejectDial(address string, want error) error {
	c, err := dial(address)
	if err == nil {
		c.Close()
	}
	return wantErr("TCP dial "+address, err, want)
}

func checkFiles(writeTarget, hostTemp string) error {
	f, err := os.CreateTemp(os.Getenv("TUKTUK_HOME"), "sandbox-probe-")
	if err != nil {
		return fmt.Errorf("state must be writable: %w", err)
	}
	f.Close()
	if err := os.Remove(f.Name()); err != nil {
		return err
	}
	f, err = os.CreateTemp(writeTarget, "sandbox-probe-")
	if err == nil {
		f.Close()
		os.Remove(f.Name())
	}
	if err := wantErr("write outside state", err, syscall.EROFS); err != nil {
		return err
	}
	if _, err := os.Stat(hostTemp); !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("host temporary file must be hidden: %v", err)
	}
	return wantErr("execute host binary", exec.Command("/usr/bin/true").Run(), syscall.EACCES)
}

func checkProcess(hostNS string) error {
	ns, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return err
	}
	if ns == hostNS {
		return errors.New("descendant shares host network namespace")
	}
	links, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return err
	}
	if len(links) != 1 || links[0].Name() != "lo" {
		return errors.New("network namespace must contain only lo")
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	for _, field := range []string{"NoNewPrivs:\t1\n", "CapEff:\t0000000000000000\n", "CapBnd:\t0000000000000000\n", "Seccomp:\t2\n"} {
		if !strings.Contains(string(status), field) {
			return fmt.Errorf("missing process restriction %q", strings.TrimSpace(field))
		}
	}
	if os.Geteuid() == 0 {
		return errors.New("descendant unexpectedly running as root")
	}
	if err := wantErr("create user namespace", syscall.Unshare(syscall.CLONE_NEWUSER), syscall.EPERM); err != nil {
		return err
	}
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err == nil {
		syscall.Close(fd)
	}
	if err := wantErr("create Unix socket", err, syscall.EAFNOSUPPORT); err != nil {
		return err
	}
	return checkLimits()
}

func checkLimits() error {
	for resource, want := range map[int]uint64{syscall.RLIMIT_NOFILE: 1024, syscall.RLIMIT_CORE: 0} {
		var limit syscall.Rlimit
		if err := syscall.Getrlimit(resource, &limit); err != nil {
			return err
		}
		if limit.Cur != want || limit.Max != want {
			return fmt.Errorf("rlimit %d: got %+v, want %d", resource, limit, want)
		}
	}
	membership, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return err
	}
	path, ok := strings.CutPrefix(strings.TrimSpace(string(membership)), "0::/")
	if !ok || path == "" {
		return fmt.Errorf("not in a dedicated cgroup v2: %q", membership)
	}
	root := filepath.Join("/sys/fs/cgroup", path)
	for name, want := range map[string]string{"pids.max": "64", "memory.max": "536870912", "memory.swap.max": "0"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(data)) != want {
			return fmt.Errorf("%s: got %q, want %s", name, data, want)
		}
	}
	cpu, err := os.ReadFile(filepath.Join(root, "cpu.max"))
	if err != nil {
		return err
	}
	quota, period, _ := strings.Cut(strings.TrimSpace(string(cpu)), " ")
	q, qerr := strconv.Atoi(quota)
	p, perr := strconv.Atoi(period)
	if qerr != nil || perr != nil || p <= 0 || q != 2*p {
		return fmt.Errorf("cpu.max: got %q, want a two-CPU quota", cpu)
	}
	return nil
}

func wantErr(action string, got, want error) error {
	if !errors.Is(got, want) {
		return fmt.Errorf("%s: got %v, want %v", action, got, want)
	}
	return nil
}
