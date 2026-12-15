// Package effect talks to operator-configured synthetic loopback receivers.
package effect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"tuktuk/internal/plan"
)

const (
	configName     = "effects.json"
	configLimit    = 64 << 10
	maxTTLSeconds  = 24 * 60 * 60
	requestTimeout = 3 * time.Second
)

type Registry map[string]Target

type Target struct {
	URL        string `json:"url"`
	Strategy   string `json:"strategy"`
	TTLSeconds int    `json:"ttlSeconds"`
}

type Intent struct {
	Action    string    `json:"action"`
	Target    Target    `json:"target"`
	Digest    string    `json:"digest"`
	Key       string    `json:"key"`
	CreatedAt time.Time `json:"createdAt"`
}

var simplePath = regexp.MustCompile(`^/(?:[A-Za-z0-9._~-]+/)*[A-Za-z0-9._~-]*$`)

// Valid checks the intrinsic target shape, independent of current grants.
func (t Target) Valid() bool {
	switch t.Strategy {
	case "idempotent":
		if t.TTLSeconds <= 0 || t.TTLSeconds > maxTTLSeconds {
			return false
		}
	case "verify", "manual":
		if t.TTLSeconds != 0 {
			return false
		}
	default:
		return false
	}
	u, err := url.Parse(t.URL)
	if err != nil || u.Scheme != "http" || t.URL != "http://"+u.Host+u.Path ||
		!simplePath.MatchString(u.Path) || (u.Path != "/" && path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/")) {
		return false
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || !ip.Is4() || !ip.IsLoopback() {
		return false
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && port != 0
}

// Load reads the optional private grants at startup. An absent file grants nothing.
func Load(root *os.Root) (Registry, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	// os.Root.OpenFile may resolve symlinks within the root. Open the fixed
	// basename directly relative to the root directory to refuse them atomically.
	fd, err := syscall.Openat(int(dir.Fd()), configName, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC|syscall.O_NOCTTY, 0)
	dir.Close()
	if errors.Is(err, fs.ErrNotExist) {
		return Registry{}, nil
	}
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: configName, Err: err}
	}
	f := os.NewFile(uintptr(fd), configName)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if (info.Mode() != 0600 && info.Mode() != 0400) || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		return nil, errors.New("effects.json must be a private regular file owned by the current user with one link")
	}
	data, err := io.ReadAll(io.LimitReader(f, configLimit+1))
	if err != nil {
		return nil, err
	}
	var grants map[string]struct {
		URL        string         `json:"url"`
		Strategy   string         `json:"strategy"`
		TTLSeconds jsontext.Value `json:"ttlSeconds"`
	}
	if len(data) > configLimit || json.Unmarshal(data, &grants, json.RejectUnknownMembers(true)) != nil || grants == nil {
		return nil, errors.New("invalid effects.json registry")
	}
	registry := make(Registry, len(grants))
	for action, grant := range grants {
		target := Target{URL: grant.URL, Strategy: grant.Strategy}
		if grant.TTLSeconds != nil && (target.Strategy != "idempotent" || json.Unmarshal(grant.TTLSeconds, &target.TTLSeconds) != nil) {
			return nil, fmt.Errorf("invalid effect TTL for action %q", action)
		}
		if !plan.ValidID(action) || !target.Valid() {
			return nil, fmt.Errorf("invalid effect grant for action %q", action)
		}
		registry[action] = target
	}
	return registry, nil
}

// A direct RoundTrip never follows redirects, and each exchange uses a fresh
// connection so the transport cannot replay a request after a stale connection.
var transport = &http.Transport{
	DisableKeepAlives:      true,
	DisableCompression:    true,
	MaxResponseHeaderBytes: configLimit,
}

// Dispatch sends the pinned compact JSON bytes. False means acceptance was not
// confirmed; it does not imply the receiver did not apply the effect.
func (r Registry) Dispatch(i Intent, body []byte, recovery bool, now func() time.Time) bool {
	target, ok := r[i.Action]
	if !ok || target != i.Target || !target.Valid() || i.Key == "" {
		return false
	}
	sum := sha256.Sum256(body)
	var digest [sha256.Size * 2]byte
	hex.Encode(digest[:], sum[:])
	if i.Digest != string(digest[:]) {
		return false
	}

	started := time.Now()
	timeout := requestTimeout
	if recovery {
		if target.Strategy == "manual" {
			return false
		}
		current := now()
		if current.Before(i.CreatedAt) {
			return false
		}
		if target.Strategy == "idempotent" {
			remaining := i.CreatedAt.Add(time.Duration(target.TTLSeconds) * time.Second).Sub(current)
			if remaining <= 0 {
				return false
			}
			timeout = min(timeout, remaining)
		}
	}

	ctx, cancel := context.WithDeadline(context.Background(), started.Add(timeout))
	defer cancel()
	if recovery && target.Strategy == "verify" {
		switch exchange(ctx, http.MethodGet, i, nil) {
		case http.StatusOK, http.StatusNoContent:
			return true
		case http.StatusNotFound:
			// Authoritative absence permits one POST, within the same time bound.
		default:
			return false
		}
	}
	switch exchange(ctx, http.MethodPost, i, body) {
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
		return true
	default:
		return false
	}
}

func exchange(ctx context.Context, method string, i Intent, body []byte) int {
	var content io.Reader
	if method == http.MethodPost {
		content = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, i.Target.URL, content)
	if err != nil {
		return 0
	}
	req.GetBody = nil
	req.Header.Set("X-TukTuk-Effect", i.Key)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		if i.Target.Strategy == "idempotent" {
			req.Header.Set("Idempotency-Key", i.Key)
		}
	}
	res, err := transport.RoundTrip(req)
	if err != nil {
		return 0
	}
	res.Body.Close()
	return res.StatusCode
}
