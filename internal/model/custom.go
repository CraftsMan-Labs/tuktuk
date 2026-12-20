package model

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"

	"tuktuk/internal/deployment"
	"tuktuk/internal/home"
	"tuktuk/internal/plan"
)

var (
	ErrCustomInput    = errors.New("invalid custom model account")
	ErrAccountExists  = errors.New("account already exists; use a new name or edit models.json")
	ErrCustomTooLarge = errors.New("adding this account would exceed the models.json size limit")
)

func customMode(mode string) bool {
	return mode == "custom" || mode == "custom-responses" || mode == "anthropic"
}

// ValidCustomBase checks a provider address before displaying a destination
// for approval. Registration independently enforces the same constraints.
func ValidCustomBase(base string) bool { return validBaseURL(base, false) }

// AddCustom runs under the caller's home lock. It never enables previously
// disabled accounts or sends the supplied key to a discovery endpoint.
func AddCustom(root *os.Root, account, base string, models []string, mode string, readKey func() (string, error)) error {
	if !customMode(mode) {
		return fmt.Errorf("%w: unsupported custom model protocol", ErrCustomInput)
	}
	if !plan.ValidID(account) || len(models) == 0 {
		return fmt.Errorf("%w: provide an account name and at least one model ID", ErrCustomInput)
	}
	if !ValidCustomBase(base) {
		return fmt.Errorf("%w: use an HTTPS base URL without credentials, query or fragment; HTTP requires a loopback IP", ErrCustomInput)
	}
	seen := make(map[string]struct{}, len(models))
	for _, name := range models {
		if _, duplicate := seen[name]; duplicate || !plan.ValidModelName(name) {
			return fmt.Errorf("%w: invalid or duplicate model ID", ErrCustomInput)
		}
		seen[name] = struct{}{}
	}
	configWriteMu.Lock()
	defer configWriteMu.Unlock()
	profile, err := deployment.Current()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrDisabled, err)
	}
	if profile != deployment.Legacy && profile != deployment.Connected {
		return ErrDisabled
	}

	// Preserve policy and other grants as written, not their compiled forms.
	var file struct {
		Profile    string                    `json:"profile"`
		Accounts   map[string]jsontext.Value `json:"accounts"`
		Governance jsontext.Value            `json:"governance,omitempty"`
	}
	raw, err := home.ReadPrivateConfig(root, configName)
	create := errors.Is(err, fs.ErrNotExist)
	if create {
		file.Profile = "connected"
	} else {
		if err != nil {
			return ErrConfig
		}
		current, err := parseConfig(raw, profile)
		if err != nil {
			return err
		}
		if current.Profile != "connected" {
			return fmt.Errorf("%w: custom accounts require the connected profile; review models.json before enabling cloud access", ErrDisabled)
		}
		info, err := root.Lstat(configName)
		if err != nil || info.Mode() != 0600 {
			return fmt.Errorf("%w: models.json must be writable with mode 0600", ErrConfig)
		}
		if _, exists := current.Accounts[account]; exists {
			return ErrAccountExists
		}
		if err := json.Unmarshal(raw, &file, json.RejectUnknownMembers(true)); err != nil {
			return ErrConfig
		}
	}
	key, err := readKey()
	if err != nil {
		return err
	}
	if !validBearer(key) {
		return fmt.Errorf("%w: invalid API key", ErrCustomInput)
	}
	g := grant{Mode: mode, URL: strings.TrimSuffix(base, "/"), Key: key, Models: models}
	if file.Accounts == nil {
		file.Accounts = make(map[string]jsontext.Value)
	}
	file.Accounts[account], err = json.Marshal(g)
	if err != nil {
		return ErrConfig
	}
	data, err := json.Marshal(file, json.Deterministic(true))
	if err != nil {
		return ErrConfig
	}
	if len(data) > 64<<10 {
		return ErrCustomTooLarge
	}
	if _, err := parseConfig(data, profile); err != nil {
		return err
	}
	if create {
		err = home.Create(root, configName, data)
	} else {
		err = home.Atomic(root, configName, data)
	}
	if errors.Is(err, fs.ErrExist) || errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) {
		return fmt.Errorf("%w: %v", ErrConfig, err)
	}
	return err
}
