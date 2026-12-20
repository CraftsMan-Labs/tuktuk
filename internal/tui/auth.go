package tui

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"

	"tuktuk/internal/model"
)

// Only launch the OAuth endpoint, never a general URL supplied by a server.
func loginURL(link string) bool {
	const prefix = "https://auth.openai.com/api/accounts/authorize?"
	raw, ok := strings.CutPrefix(link, prefix)
	if !ok || printable(link) != link || strings.ContainsAny(raw, " #\\") {
		return false
	}
	q, err := url.ParseQuery(raw)
	if err != nil || len(q["redirect_uri"]) != 1 || q.Get("state") == "" || q.Get("code_challenge_method") != "S256" {
		return false
	}
	back, err := url.Parse(q.Get("redirect_uri"))
	return err == nil && back.Port() != "" && q.Get("redirect_uri") == "http://127.0.0.1:"+back.Port()+"/auth/callback"
}

func (s api) connect(ctx context.Context, q query, out chan<- update) {
	var u update
	defer func() { out <- u }()
	body := encoded(map[string]any{"account": q.id, "setup": q.setup})
	res, err := s.open(ctx, "models/connect", []byte(body), false)
	if err != nil {
		u.err = err
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		u.err = errors.New("Cannot sign in: " + http.StatusText(res.StatusCode))
		return
	}
	r := bufio.NewReaderSize(res.Body, 8192)
	line, err := r.ReadSlice('\n')
	var start struct {
		URL string `json:"url"`
	}
	if err != nil || json.Unmarshal(line, &start) != nil || !loginURL(start.URL) {
		u.err = errors.New("Invalid sign-in link. Browser not opened.")
		return
	}
	out <- update{link: start.URL}
	var account model.Account
	reader := io.LimitedReader{R: r, N: 2 << 20}
	if json.UnmarshalRead(&reader, &account) != nil || reader.N == 0 {
		u.err = errors.New("Sign-in interrupted. Check /model.")
		return
	}
	switch account.Status {
	case "ready":
		if account.Account != q.id || account.Mode != "chatgpt" || !model.ValidBinding(account.Binding) || len(account.Models) == 0 {
			u.err = errors.New("Invalid account. Check /model.")
			return
		}
		u.accounts = []model.Account{account}
	case "consent-required":
		u.err = errors.New("Plan use not granted. Retry /login.")
	case "no-models":
		u.err = errors.New("No eligible models. Check ChatGPT access.")
	case "config-changed", "disabled":
		u.err = errors.New("Account policy changed. Check /model.")
	case "audit-failed":
		u.err = errors.New("Audit unavailable. Check sign-in status.")
	default:
		u.err = errors.New("Sign-in not completed. Retry /login.")
	}
}

func (s api) disconnect(ctx context.Context, account string) error {
	res, err := s.open(ctx, "models/logout", []byte(encoded(map[string]string{"account": account})), false)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusNoContent:
		return nil
	case http.StatusBadGateway:
		return model.ErrRevocation
	default:
		return errors.New("Sign-out failed. Check /model.")
	}
}

func (a *console) authResult(q query, u update) {
	c := &a.chat
	if q.kind == "disconnect" {
		a.suspendModelAccount(q.id)
		if (u.err == nil || errors.Is(u.err, model.ErrRevocation)) && c.target.account == q.id {
			c.resetSession()
			c.target = destination{}
		}
	}
	a.openChat()
	if u.err != nil {
		a.notice = u.err.Error()
		if errors.Is(u.err, model.ErrRevocation) {
			a.notice = "Local logout only. Revoke in ChatGPT settings."
		}
		return
	}
	switch q.kind {
	case "disconnect":
		a.notice = "Signed out of " + q.id
	case "connect":
		if q.setup {
			a.showModels(u.accounts)
		} else {
			c.forgetAccount(q.id)
			c.addAccounts(u.accounts)
			a.checkModelTarget(q.id)
			a.presentModels()
		}
		a.notice = "Signed in. Choose a ChatGPT model."
	default:
		if len(u.options.Accounts) == 0 {
			a.notice = "No ChatGPT account allowed by policy."
			return
		}
		if q.kind == "logout" && u.options.Setup {
			a.notice = "No ChatGPT account configured."
			return
		}
		preferred := q.id
		if preferred == "" {
			preferred = c.target.account
		}
		c.choice = max(0, slices.Index(u.options.Accounts, preferred))
		c.auth, a.layer = u.options, q.kind
		a.authDetails()
	}
}

func (a *console) authDetails() {
	c := &a.chat
	account := c.auth.Accounts[c.choice]
	if a.layer == "logout" {
		a.lines = []string{"Sign out of ChatGPT   /   " + account, "", "Remove the local session and request revocation at OpenAI.", "This affects every client using this account. Run history stays local."}
	} else {
		a.lines = []string{"Continue with ChatGPT   /   " + account, "", "Sign in at auth.openai.com in your browser.", "Eligible requests use your ChatGPT plan or credits.", "Manage usage: https://chatgpt.com/settings/usage"}
		if c.auth.Setup {
			a.lines = append(a.lines, "", "Enable cloud access for this home after sign-in.", "Save the currently visible ChatGPT models in private models.json.")
		}
		a.lines = append(a.lines, "No chat messages will be sent during sign-in.")
	}
	a.scroll = 0
	a.rebuild()
}

func (a *console) authKey(name string) {
	c := &a.chat
	switch name {
	case "up", "down":
		c.choice = cycle(c.choice, len(c.auth.Accounts), name)
		a.authDetails()
	case "enter":
		if a.scroll < a.maxScroll() {
			a.move("pgdn")
			return
		}
		kind := "connect"
		if a.layer == "logout" {
			kind = "disconnect"
		}
		a.load(query{kind: kind, id: c.auth.Accounts[c.choice], setup: c.auth.Setup})
	}
}

func (a *console) suspendModelAccount(account string) {
	a.chat.forgetAccount(account)
	if a.chat.target.account == account {
		// A canceled or interrupted auth request can leave a different
		// credential behind. Keep history readable, but require selection
		// against a confirmed catalog before it can be sent again.
		a.chat.target.mode = ""
		a.chat.tools = false
	}
}

func (a *console) browserLogin(link string) {
	a.suspendModelAccount(a.pending.id)
	a.layer, a.chat.link, a.scroll = "browser", link, 0
	a.lines = []string{"Continue with ChatGPT", "", "Finish sign-in in your browser on this computer.", "Return here to select a model. The link expires in 10 minutes.", "", "Press u to show the private sign-in link."}
	a.rebuild()
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		a.loginLink()
		return
	}
	// Never execute a shell command from the workspace or a server response.
	cmd := exec.Command("/usr/bin/xdg-open", link)
	cmd.Dir = "/"
	if cmd.Start() != nil {
		a.loginLink()
		return
	}
	go cmd.Wait()
}

func (a *console) loginLink() {
	a.lines = []string{"Open this private link on this computer. Do not share it.", "", a.chat.link}
	a.scroll = 0
	a.rebuild()
}
