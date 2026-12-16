package connector

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	"tuktuk/internal/home"
)

const (
	configName      = "connectors.json"
	signaturePrefix = "sha256="
	maxSkewSeconds  = 300
)

type Registry map[string]Grant

type Grant struct {
	Route
	key *[sha256.Size]byte
}

// Load reads the optional private grants. An absent file grants nothing.
func Load(root *os.Root) (Registry, error) {
	data, err := home.ReadPrivateConfig(root, configName)
	if errors.Is(err, fs.ErrNotExist) {
		return Registry{}, nil
	}
	if err != nil {
		return nil, err
	}
	var config map[string]struct {
		Secret   string         `json:"secret"`
		Adapter  string         `json:"adapter"`
		Event    string         `json:"event"`
		PlanID   string         `json:"planId"`
		Callback jsontext.Value `json:"callback"`
	}
	if json.Unmarshal(data, &config, json.RejectUnknownMembers(true)) != nil || config == nil {
		return nil, errors.New("invalid connectors.json registry")
	}
	registry := make(Registry, len(config))
	keys := make(map[string]struct{}, len(config))
	for source, cfg := range config {
		route := Route{Source: source, Adapter: cfg.Adapter, Event: cfg.Event, PlanID: cfg.PlanID}
		if cfg.Callback != nil && (json.Unmarshal(cfg.Callback, &route.Callback, json.RejectUnknownMembers(true)) != nil || route.Callback == nil) {
			return nil, errors.New("invalid connectors.json callback")
		}
		key := new([sha256.Size]byte)
		if !route.Valid() || !decodeHash(key, cfg.Secret) {
			return nil, errors.New("invalid connectors.json grant")
		}
		if _, duplicate := keys[cfg.Secret]; duplicate {
			return nil, errors.New("connectors.json secrets must be unique")
		}
		keys[cfg.Secret] = struct{}{}
		registry[source] = Grant{Route: route, key: key}
	}
	return registry, nil
}

// Sign signs the exact bytes sent on the wire, using the source-specific key.
func (g Grant) Sign(timestamp string, body []byte) string {
	if g.key == nil {
		return ""
	}
	var digest [sha256.Size]byte
	var signature [len(signaturePrefix) + 2*sha256.Size]byte
	copy(signature[:], signaturePrefix)
	hex.Encode(signature[len(signaturePrefix):], g.digest(timestamp, body, digest[:0]))
	return string(signature[:])
}

func (g Grant) Verify(timestamp, signature string, body []byte, now time.Time) bool {
	if g.key == nil {
		return false
	}
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || strconv.FormatInt(seconds, 10) != timestamp {
		return false
	}
	earliest, latest := seconds, now.Unix()
	if earliest > latest {
		earliest, latest = latest, earliest
	}
	// The unsigned distance cannot overflow even at opposite int64 extremes.
	if uint64(latest)-uint64(earliest) > maxSkewSeconds {
		return false
	}
	encoded, ok := strings.CutPrefix(signature, signaturePrefix)
	var received, expected [sha256.Size]byte
	return ok && decodeHash(&received, encoded) && hmac.Equal(received[:], g.digest(timestamp, body, expected[:0]))
}

func (g Grant) digest(timestamp string, body, dst []byte) []byte {
	mac := hmac.New(sha256.New, g.key[:])
	mac.Write([]byte("v1\n" + g.Source + "\n" + timestamp + "\n"))
	mac.Write(body)
	return mac.Sum(dst)
}

func decodeHash(dst *[sha256.Size]byte, text string) bool {
	if len(text) != 2*len(dst) || strings.ContainsAny(text, "ABCDEF") {
		return false
	}
	_, err := hex.Decode(dst[:], []byte(text))
	return err == nil
}
