package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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
	apiPrefix      = "/api/v1"
	readyTimeout   = 5 * time.Second
	requestTimeout = 2 * time.Second
	stopTimeout    = 2 * time.Second
	readyPoll      = 2 * time.Millisecond
	maxResponse    = 1 << 20
)

type serverProcess struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error // Published by closing done.
}

func withServer(ctx context.Context, executable, home string, use func(client, int, time.Duration, []string) error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := exec.Command(executable, "serve")
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "TUKTUK_HOME=" + home, "TMPDIR=" + home,
		"TUKTUK_PROFILE=air-gapped", "LC_ALL=C", "TZ=UTC"}
	cmd.Stderr = os.Stderr
	began := time.Now()
	if err := cmd.Start(); err != nil {
		return err
	}
	process := serverProcess{cmd: cmd, done: make(chan struct{})}
	go func() {
		process.err = cmd.Wait()
		close(process.done)
	}()
	defer func() { err = errors.Join(err, process.stop()) }()

	api, plans, err := process.ready(ctx, home)
	if err != nil {
		return err
	}
	ready := time.Since(began)
	defer api.http.CloseIdleConnections()
	return use(api, cmd.Process.Pid, ready, plans)
}

func (p *serverProcess) stop() error {
	select {
	case <-p.done:
		return errors.Join(errors.New("server exited before shutdown"), p.err)
	default:
	}
	cause := p.cmd.Process.Signal(syscall.SIGTERM)
	if cause == nil || errors.Is(cause, os.ErrProcessDone) {
		timer := time.NewTimer(stopTimeout)
		defer timer.Stop()
		select {
		case <-p.done:
			return p.err
		case <-timer.C:
			cause = errors.New("server shutdown timed out")
		}
	}
	killErr := p.cmd.Process.Kill()
	if errors.Is(killErr, os.ErrProcessDone) {
		killErr = nil
	}
	timer := time.NewTimer(stopTimeout)
	defer timer.Stop()
	select {
	case <-p.done:
		return errors.Join(cause, killErr)
	case <-timer.C:
		return errors.Join(cause, killErr, errors.New("server did not exit after kill"))
	}
}

func (p *serverProcess) ready(ctx context.Context, home string) (client, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	poll := time.NewTicker(readyPoll)
	defer poll.Stop()
	var address string
	for {
		var err error
		address, err = readDiscovery(home, "address")
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return client{}, nil, err
		}
		select {
		case <-p.done:
			return client{}, nil, errors.New("server exited before publishing its address")
		case <-ctx.Done():
			return client{}, nil, fmt.Errorf("waiting for server address: %w", ctx.Err())
		case <-poll.C:
		}
	}
	if !loopbackAddress(address) {
		return client{}, nil, errors.New("server address must be 127.0.0.1 with a nonzero port")
	}
	secret, err := readDiscovery(home, "secret")
	if err != nil {
		return client{}, nil, err
	}
	var token [32]byte
	if len(secret) != hex.EncodedLen(len(token)) {
		return client{}, nil, errors.New("invalid temporary server credential")
	}
	if _, err := hex.Decode(token[:], []byte(secret)); err != nil {
		return client{}, nil, errors.New("invalid temporary server credential")
	}

	api := client{origin: "http://" + address, secret: secret, http: &http.Client{
		Transport: &http.Transport{MaxConnsPerHost: workers, MaxIdleConnsPerHost: workers},
		Timeout:   requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
	var plans []string
	if err := api.request(ctx, http.MethodGet, "/plans", nil, &plans); err != nil {
		api.http.CloseIdleConnections()
		return client{}, nil, fmt.Errorf("authenticated readiness: %w", err)
	}
	return api, plans, nil
}

func loopbackAddress(address string) bool {
	endpoint, err := netip.ParseAddrPort(address)
	return err == nil && endpoint.Addr() == netip.AddrFrom4([4]byte{127, 0, 0, 1}) && endpoint.Port() != 0
}

func readDiscovery(home, name string) (string, error) {
	f, err := os.OpenFile(filepath.Join(home, name), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	const maxBytes = 64
	if !info.Mode().IsRegular() || info.Size() > maxBytes {
		return "", fmt.Errorf("invalid server %s file", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxBytes {
		return "", fmt.Errorf("invalid server %s file", name)
	}
	return string(data), nil
}

type client struct {
	origin, secret string
	http           *http.Client
}

func (c client) request(ctx context.Context, method, path string, body []byte, dest any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.origin+apiPrefix+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.secret)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s: HTTP %d", method, path, res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil {
		return err
	}
	if len(data) > maxResponse {
		return fmt.Errorf("%s %s: response too large", method, path)
	}
	if err := json.Unmarshal(data, dest); err != nil {
		return fmt.Errorf("%s %s: invalid JSON response: %w", method, path, err)
	}
	return nil
}

func idleRSS(pid int) (int64, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			fields := strings.Fields(value)
			if len(fields) == 2 && fields[1] == "kB" {
				if kib, err := strconv.ParseInt(fields[0], 10, 53); err == nil && kib > 0 {
					return kib * 1024, nil
				}
			}
		}
	}
	return 0, fmt.Errorf("no valid VmRSS in /proc/%d/status", pid)
}
