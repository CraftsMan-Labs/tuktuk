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
	"time"

	"tuktuk/internal/deployment"
	"tuktuk/internal/home"
	"tuktuk/internal/plan"
)

const (
	configName     = "effects.json"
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

// Load reads the optional private grants. An absent file grants nothing.
func Load(root *os.Root) (Registry, error) {
	registry, _, err := LoadGrants(root)
	return registry, err
}

// LoadGrants reads the private targets and gates under the deployment ceiling.
func LoadGrants(root *os.Root) (Registry, map[string]Gate, error) {
	profile, err := deployment.Current()
	if err != nil {
		return nil, nil, err
	}
	data, err := home.ReadPrivateConfig(root, configName)
	if errors.Is(err, fs.ErrNotExist) {
		return Registry{}, map[string]Gate{}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var grants map[string]struct {
		URL        string         `json:"url"`
		Strategy   string         `json:"strategy"`
		TTLSeconds jsontext.Value `json:"ttlSeconds"`
		Gate       Gate           `json:"gate"`
	}
	if json.Unmarshal(data, &grants, json.RejectUnknownMembers(true)) != nil || grants == nil {
		return nil, nil, errors.New("invalid effects.json registry")
	}
	var registry Registry
	var gates map[string]Gate
	if profile != deployment.AirGapped {
		registry = make(Registry, len(grants))
		gates = make(map[string]Gate)
	}
	for action, grant := range grants {
		target := Target{URL: grant.URL, Strategy: grant.Strategy}
		if grant.TTLSeconds != nil && (target.Strategy != "idempotent" || json.Unmarshal(grant.TTLSeconds, &target.TTLSeconds) != nil) {
			return nil, nil, fmt.Errorf("invalid effect TTL for action %q", action)
		}
		if !plan.ValidID(action) || !target.Valid() {
			return nil, nil, fmt.Errorf("invalid effect grant for action %q", action)
		}
		if profile == deployment.AirGapped {
			continue
		}
		registry[action] = target
		if grant.Gate.Version != "" {
			gates[action] = grant.Gate
		}
	}
	return registry, gates, nil
}

// A direct RoundTrip never follows redirects, and each exchange uses a fresh
// connection so the transport cannot replay a request after a stale connection.
var transport = &http.Transport{
	DisableKeepAlives:      true,
	DisableCompression:    true,
	MaxResponseHeaderBytes: 64 << 10,
}

// Dispatch sends the pinned compact JSON bytes. False means acceptance was not
// confirmed; it does not imply the receiver did not apply the effect.
// A verify recovery may resend after a 404 only if reauthorize confirms the
// grant is still current after the verification exchange.
func (r Registry) Dispatch(ctx context.Context, i Intent, body []byte, recovery bool, now func() time.Time, reauthorize func() bool) bool {
	if ctx.Err() != nil {
		return false
	}
	profile, err := deployment.Current()
	if err != nil || profile == deployment.AirGapped {
		return false
	}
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

	ctx, cancel := context.WithDeadline(ctx, started.Add(timeout))
	defer cancel()
	if recovery && target.Strategy == "verify" {
		switch exchange(ctx, http.MethodGet, i, nil) {
		case http.StatusOK, http.StatusNoContent:
			return true
		case http.StatusNotFound:
			if ctx.Err() != nil || reauthorize == nil || !reauthorize() {
				return false
			}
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
	if ctx.Err() != nil {
		return 0
	}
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
