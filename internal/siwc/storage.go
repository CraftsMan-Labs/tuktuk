package siwc

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"syscall"
	"time"

	"tuktuk/internal/home"
	"tuktuk/internal/plan"
)

const (
	stateDir    = "siwc"
	hostFile    = "host-id"
	sessionFile = "session.json"
	maxSession  = 64 << 10
)

var (
	errStorage = errors.New("cannot access the private ChatGPT session store")
	validHost  = regexp.MustCompile(`^urn:uuid:[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
)

type session struct {
	ClientID    string   `json:"client_id,omitempty"`
	Subject     string   `json:"subject,omitempty"`
	Email       string   `json:"email,omitempty"`
	IDToken     string   `json:"id_token,omitempty"`
	Access      string   `json:"access_token,omitempty"`
	Refresh     string   `json:"refresh_token,omitempty"`
	Scopes      []string `json:"scopes,omitempty"`
	ExpiresAt   int64    `json:"expires_at,omitempty"`
	Pending     string   `json:"pending,omitempty"`
	RetryClient string   `json:"retry_client_id,omitempty"`
}

func (s *session) clear() {
	*s = session{ClientID: s.ClientID, Subject: s.Subject, Email: s.Email}
}

func privateDir(root *os.Root, path string, create bool) (*os.Root, error) {
	check := home.Check
	if create {
		check = home.Dir
	}
	if err := check(root, path); err != nil {
		return nil, err
	}
	dir, err := root.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	st, err := dir.Stat(".")
	if err != nil || st.Mode() != fs.ModeDir|0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		dir.Close()
		return nil, errStorage
	}
	return dir, nil
}

func accountDir(root *os.Root, account string, create bool) (*os.Root, error) {
	if !plan.ValidID(account) {
		return nil, errInvalidAccount
	}
	return privateDir(root, stateDir+"/accounts/"+account, create)
}

// Lock the directory inode, not the credential file that atomic writes replace.
func lock(ctx context.Context, dir *os.Root) (*os.File, error) {
	f, err := dir.Open(".")
	if err != nil {
		return nil, errStorage
	}
	for {
		if err := ctx.Err(); err != nil {
			f.Close()
			return nil, err
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EINTR {
			f.Close()
			return nil, errStorage
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func load(dir *os.Root) (session, error) {
	var s session
	data, err := home.ReadPrivateConfig(dir, sessionFile)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil || json.Unmarshal(data, &s, json.RejectUnknownMembers(true)) != nil ||
		(s.ClientID != "" && (!issuedClient(s.ClientID) || s.Subject == "")) ||
		(s.ClientID == "" && s.Subject != "") || (s.RetryClient != "" && !issuedClient(s.RetryClient)) {
		return session{}, errStorage
	}
	return s, nil
}

func save(dir *os.Root, s session) error {
	b, err := json.Marshal(s)
	if err != nil || len(b) > maxSession || home.Atomic(dir, sessionFile, b) != nil {
		return errStorage
	}
	return nil
}

func hostID(ctx context.Context, root *os.Root) (string, error) {
	dir, err := privateDir(root, stateDir, true)
	if err != nil {
		return "", errStorage
	}
	defer dir.Close()
	f, err := lock(ctx, dir)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := home.ReadPrivateConfig(dir, hostFile)
	if !errors.Is(err, fs.ErrNotExist) {
		if err != nil || !validHost.Match(data) {
			return "", errStorage
		}
		return string(data), nil
	}
	var uuid [16]byte
	rand.Read(uuid[:])
	uuid[6] = uuid[6]&0x0f | 0x40
	uuid[8] = uuid[8]&0x3f | 0x80
	id := fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", uuid[:4], uuid[4:6], uuid[6:8], uuid[8:10], uuid[10:])
	if home.Atomic(dir, hostFile, []byte(id)) != nil {
		return "", errStorage
	}
	return id, nil
}
