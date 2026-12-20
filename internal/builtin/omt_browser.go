package builtin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

var browserPlugin = Plugin{
	ID: "omt-browser", Title: "Isolated browser", Permission: "network:isolated-webdriver",
	Description: "Drive a new disposable browser in an owner-approved, network-restricted WebDriver service. Review navigation, clicks, typing, and captures before sending them.",
	Open: openOMTBrowser, SetEnabled: setOMTBrowserEnabled,
}

const browserSetup = `Create omt-browser.json in the TukTuk home (owner only, mode 0600 or 0400):

{
  "endpoint": "http://127.0.0.1:4444",
  "browser": "chrome",
  "isolated": true,
  "origins": ["http://127.0.0.1:8080"]
}

Use a dedicated W3C WebDriver service (e.g. Selenium with Chrome or Firefox). The endpoint is its base URL; HTTPS is required except for loopback HTTP. An optional "token" authenticates TukTuk to the service, not the visited site. Address loopback sites from the browser service's own network namespace.

Before setting "isolated": true, configure the service to create a fresh, sandboxed browser with no personal profile, credentials, host mounts, or file transfers. Enforce a maximum 10-minute session lifetime and restrict browser egress to approved origins, including redirects, page scripts, subresources and connections opened by clicks. TukTuk checks the active URL and window; WebDriver itself does not enforce network isolation.

Start explicitly, navigate to an approved URL, inspect text, and target elements with CSS selectors. Typing appends text. Capture produces a small text preview; it does not publish a file. Closing or disabling revokes local access and requests remote cleanup; the service's lifetime limit also applies after a disconnect.`

const browserLifetime = 10 * time.Minute

var omtBrowsers = struct {
	sync.Mutex
	states map[*os.Root]*omtBrowserState
}{states: make(map[*os.Root]*omtBrowserState)}

type browserConfig struct {
	Endpoint string `json:"endpoint"`
	Browser string `json:"browser"`
	Token string `json:"token,omitempty"`
	Isolated bool `json:"isolated"`
	Origins []string `json:"origins"`
	allowed map[string]bool
}

func loadBrowserConfig(root *os.Root) (browserConfig, bool, error) {
	var cfg browserConfig
	configured, err := readConnectedConfig(root, "omt-browser.json", &cfg)
	if err != nil || !configured {
		return cfg, configured, err
	}
	if !cfg.Isolated || (cfg.Browser != "chrome" && cfg.Browser != "firefox") || !mcpEndpointOK(cfg.Endpoint) || strings.ContainsAny(cfg.Endpoint, "?\\") || !connectedTokenOK(cfg.Token) || len(cfg.Origins) < 1 || len(cfg.Origins) > 16 {
		return cfg, false, errors.New("Invalid omt-browser.json. Set isolated:true, choose chrome or firefox, and provide a WebDriver base URL and 1–16 approved origins.")
	}
	cfg.allowed = make(map[string]bool, len(cfg.Origins))
	for _, raw := range cfg.Origins {
		u, origin := browserSite(raw)
		if u == nil || strings.ContainsAny(raw, "?#") || (u.Path != "" && u.Path != "/") || cfg.allowed[origin] {
			return cfg, false, errors.New("Invalid or repeated browser origin. Provide exact HTTPS or loopback HTTP origins without paths, queries, credentials, or fragments.")
		}
		cfg.allowed[origin] = true
	}
	return cfg, true, nil
}

func browserSite(raw string) (*url.URL, string) {
	base, _, _ := strings.Cut(raw, "#")
	if len(raw) > 1536 || strings.ContainsAny(raw, "\\") || strings.IndexFunc(raw, func(r rune) bool { return r <= ' ' || r >= 0x7f }) >= 0 || !mcpEndpointOK(base) {
		return nil, ""
	}
	u, err := url.Parse(raw)
	if err != nil || strings.Contains(u.Hostname(), "%") {
		return nil, ""
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	n, _ := strconv.Atoi(port)
	return u, u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), strconv.Itoa(n))
}

func (cfg browserConfig) approves(raw string) bool {
	_, origin := browserSite(raw)
	return cfg.allowed[origin]
}

func (cfg browserConfig) same(other browserConfig) bool {
	return cfg.Endpoint == other.Endpoint && cfg.Token == other.Token && cfg.Browser == other.Browser && cfg.Isolated == other.Isolated && slices.Equal(cfg.Origins, other.Origins)
}

type omtBrowserState struct {
	mu sync.Mutex
	ctx context.Context
	cancel context.CancelFunc
	nonce string
	revision uint64
	session *omtBrowserSession
	pending *browserReview
	receipt *browserReceipt
	blockedUntil time.Time
}

type omtBrowserSession struct {
	cfg browserConfig
	id, window, location string
	deadline time.Time
	timer *time.Timer
}

type browserReview struct {
	key, op, location, input, element string
	target browserTarget
	cfg browserConfig
	expires time.Time
}

type browserReceipt struct {
	key string
	revision uint64
	expires time.Time
	page Page
	err error
}

type browserTarget struct {
	Selector string `json:"selector"`
	Text string `json:"text"`
}

func setOMTBrowserEnabled(host Host, enabled bool) {
	omtBrowsers.Lock()
	state := omtBrowsers.states[host.Root]
	if enabled && state == nil {
		ctx, cancel := context.WithCancel(context.Background())
		omtBrowsers.states[host.Root] = &omtBrowserState{ctx: ctx, cancel: cancel, nonce: rand.Text()}
	} else if !enabled {
		delete(omtBrowsers.states, host.Root)
	}
	omtBrowsers.Unlock()
	if !enabled && state != nil {
		state.cancel()
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.session != nil {
			state.close()
		}
	}
}

func (state *omtBrowserState) selected(root *os.Root, cfg browserConfig, op string) string {
	return connectedSelection(root, "browser-"+op, state.nonce, struct {
		Revision uint64
		Config browserConfig
	}{state.revision, cfg})
}

func openOMTBrowser(ctx context.Context, host Host, req Request) (Page, error) {
	if len(req.Key) > 128 || len(req.Input) > 4096 || (req.Op != "review-navigate" && req.Op != "review-click" && req.Op != "review-type" && req.Input != "") {
		return Page{}, ErrInvalid
	}
	omtBrowsers.Lock()
	state := omtBrowsers.states[host.Root]
	omtBrowsers.Unlock()
	if state == nil {
		return Page{}, ErrDisabled
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.ctx.Err() != nil {
		return Page{}, ErrDisabled
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	cfg, configured, err := loadBrowserConfig(host.Root)
	if req.Op == "open" {
		if req.Key != "" {
			return Page{}, ErrInvalid
		}
		if err != nil && state.session == nil {
			return Page{}, err
		}
		return state.page(host.Root, cfg, configured, ""), nil
	}
	if req.Op == "apply" {
		if receipt := state.receipt; receipt != nil && receipt.key == req.Key && receipt.revision == state.revision && time.Now().Before(receipt.expires) && (state.session == nil || configured && state.session.cfg.same(cfg)) {
			return receipt.page, receipt.err
		}
		review := state.pending
		if review == nil || review.key != req.Key {
			return Page{}, errors.New("Browser approval is stale or invalid. Review the action again.")
		}
		state.pending, state.receipt = nil, nil
		if !time.Now().Before(review.expires) {
			return Page{}, errors.New("Browser approval expired. Review the action again.")
		}
		var page Page
		var applyErr error
		if review.op == "review-close" {
			note := "Browser session closed."
			if !state.close() {
				note = "Browser access was revoked locally, but remote cleanup could not be confirmed. The service must expire the session."
			}
			page = state.page(host.Root, cfg, configured, note)
		} else if err != nil || !configured || !review.cfg.same(cfg) {
			return Page{}, errors.New("Browser approval changed. Reopen the plugin and review the current configuration.")
		} else {
			page, applyErr = state.apply(ctx, host.Root, cfg, review)
		}
		state.receipt = &browserReceipt{key: req.Key, revision: state.revision, expires: review.expires, page: page, err: applyErr}
		return page, applyErr
	}
	if req.Op == "review-close" && state.session != nil {
		cfg = state.session.cfg
	} else if err != nil {
		return Page{}, err
	} else if !configured || state.session != nil && !state.session.cfg.same(cfg) {
		return Page{}, errors.New("Browser approval changed or is missing. Reopen the plugin; close any old session before starting again.")
	}
	if req.Key != state.selected(host.Root, cfg, req.Op) {
		return Page{}, errors.New("Stale or invalid browser action. Reopen the plugin and review the current session.")
	}
	if req.Op == "inspect" && state.session != nil {
		return state.inspect(ctx, host.Root, cfg), nil
	}
	return state.review(ctx, cfg, req)
}

func (state *omtBrowserState) page(root *os.Root, cfg browserConfig, configured bool, note string) Page {
	var page Page
	var text strings.Builder
	if note != "" {
		text.WriteString(note + "\n\n")
	}
	action := func(label, op, prompt string) {
		page.Actions = append(page.Actions, Action{Label: label, Op: op, Key: state.selected(root, cfg, op), Prompt: prompt})
	}
	if s := state.session; s != nil {
		if configured && s.cfg.same(cfg) {
			fmt.Fprintf(&text, "Disposable %s session at %s\n", cfg.Browser, connectedDestination(cfg.Endpoint, cfg.Token))
			if cfg.approves(s.location) {
				fmt.Fprintf(&text, "Last verified URL: %s\n", s.text(s.location, 1536))
			}
			action("Inspect page", "inspect", "")
			if s.location != "" {
				action("Navigate", "review-navigate", "Approved destination URL")
			}
			if cfg.approves(s.location) {
				action("Click an element", "review-click", "CSS selector")
				action("Type into an element", "review-type", `JSON: {"selector":"#field","text":"Example"}`)
				action("Capture screenshot preview", "review-capture", "")
			}
		} else {
			text.WriteString("Browser approval changed. This session can only be closed.\n")
		}
		cfg = s.cfg
		action("Close and revoke browser session", "review-close", "")
	} else if time.Now().Before(state.blockedUntil) {
		text.WriteString("A prior session may still exist remotely. Wait for the service lifetime to expire before starting another.\n")
	} else if configured {
		fmt.Fprintf(&text, "Approved %s WebDriver: %s\n", cfg.Browser, connectedDestination(cfg.Endpoint, cfg.Token))
		text.WriteString("Approved origins:\n")
		for _, origin := range cfg.Origins {
			fmt.Fprintf(&text, "  %s\n", connectedText(origin, 1536, cfg.Token))
		}
		action("Start disposable browser", "review-start", "")
	}
	page.Text = text.String()
	if note == "" {
		page.Text += "\n" + browserSetup
	}
	return page
}

func (state *omtBrowserState) review(parent context.Context, cfg browserConfig, req Request) (Page, error) {
	var text string
	review := &browserReview{key: rand.Text(), op: req.Op, cfg: cfg, expires: time.Now().Add(2*time.Minute)}
	s := state.session
	switch req.Op {
	case "review-start":
		if s != nil || time.Now().Before(state.blockedUntil) {
			return Page{}, ErrInvalid
		}
		text = "Start a fresh " + cfg.Browser + " browser at " + connectedDestination(cfg.Endpoint, cfg.Token) + "?"
	case "review-close":
		if s == nil {
			return Page{}, ErrInvalid
		}
		text = "Revoke access and request deletion of the disposable session at " + connectedDestination(cfg.Endpoint, cfg.Token) + "?"
	case "review-navigate", "review-click", "review-type", "review-capture":
		if s == nil || s.location == "" || !time.Now().Before(s.deadline) || req.Op != "review-navigate" && !cfg.approves(s.location) {
			return Page{}, errors.New("Inspect a verified browser page before reviewing that action.")
		}
		if cfg.Token != "" && (strings.Contains(req.Input, cfg.Token) || strings.Contains(s.location, cfg.Token)) {
			return Page{}, errors.New("Do not send service credentials to the browser.")
		}
		review.location = s.location
		text = "Current browser location: " + s.text(s.location, 1536) + "\n"
		switch req.Op {
		case "review-navigate":
			review.input = strings.TrimSpace(req.Input)
			if !cfg.approves(review.input) {
				return Page{}, errors.New("The navigation URL is not in an approved browser origin.")
			}
			text += "Navigate to: " + review.input
		case "review-click":
			review.target.Selector = strings.TrimSpace(req.Input)
			if !validBrowserSelector(review.target.Selector) {
				return Page{}, errors.New("Provide a single CSS selector of 1–512 bytes.")
			}
			text += "Click the unique element matching CSS selector: " + s.text(review.target.Selector, 3072)
		case "review-type":
			if json.Unmarshal([]byte(req.Input), &review.target, json.RejectUnknownMembers(true)) != nil || !validBrowserSelector(review.target.Selector) || !validBrowserTyping(review.target.Text) || cfg.Token != "" && strings.Contains(review.target.Text, cfg.Token) {
				return Page{}, errors.New("Provide JSON with a CSS selector of 1–512 bytes and ordinary text of 1–1024 bytes. Special keys and credentials are not accepted.")
			}
			text += "Type into the unique element matching CSS selector: " + s.text(review.target.Selector, 3072) + "\nText to append: " + s.text(review.target.Text, 6144)
		case "review-capture":
			text += "Capture the current viewport as a text preview? Nothing will be published."
		}
	default:
		return Page{}, ErrInvalid
	}
	if review.target.Selector != "" {
		ctx, cancel := state.requestContext(parent)
		defer cancel()
		if loc, err := s.position(ctx); err != nil || loc != review.location {
			return Page{}, errors.New("The browser changed before the element could be reviewed. Inspect the current page first.")
		}
		element, err := s.find(ctx, review.target.Selector)
		if err != nil {
			return Page{}, err
		}
		var label string
		if err := s.call(ctx, http.MethodGet, "/element/"+element+"/text", nil, &label, 128<<10); err != nil {
			return Page{}, err
		}
		if loc, err := s.position(ctx); err != nil || loc != review.location {
			return Page{}, errors.New("The browser changed while reviewing the element. Inspect the current page first.")
		}
		review.element = element
		if label != "" {
			text += "\nUntrusted element text: " + s.text(label, 512)
		}
	}
	state.pending = review
	return Page{Text: text, Actions: []Action{{Label: "Apply reviewed browser action", Op: "apply", Key: review.key, Confirm: "Perform this browser action once? It may have external effects."}}}, nil
}

func validBrowserSelector(selector string) bool {
	return len(selector) > 0 && len(selector) <= 512 && utf8.ValidString(selector) && !strings.ContainsFunc(selector, unicode.IsControl)
}

func validBrowserTyping(value string) bool {
	// WebDriver treats private-use code points as special key presses.
	return len(value) > 0 && len(value) <= 1024 && !strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Co, r)
	})
}

func (state *omtBrowserState) requestContext(parent context.Context) (context.Context, func()) {
	deadline := time.Now().Add(15*time.Second)
	if state.session != nil && state.session.deadline.Before(deadline) {
		deadline = state.session.deadline
	}
	ctx, cancel := context.WithDeadline(parent, deadline)
	stop := context.AfterFunc(state.ctx, cancel)
	if state.ctx.Err() != nil {
		cancel()
	}
	return ctx, func() { stop(); cancel() }
}

func (state *omtBrowserState) apply(parent context.Context, root *os.Root, cfg browserConfig, review *browserReview) (Page, error) {
	state.revision++
	ctx, cancel := state.requestContext(parent)
	defer cancel()
	if review.op == "review-start" {
		return state.start(ctx, root, cfg)
	}
	s := state.session
	if s == nil || s.location != review.location {
		return Page{}, errors.New("The browser changed since this review. Inspect and review the action again.")
	}
	current, err := s.position(ctx)
	if err != nil || current != review.location {
		s.location = ""
		return state.page(root, cfg, true, "The browser location or window changed. No reviewed action was sent; inspect or close the session."), nil
	}
	var element string
	if review.op == "review-click" || review.op == "review-type" {
		element, err = s.find(ctx, review.target.Selector)
		if err != nil {
			return state.page(root, cfg, true, err.Error()+" No click or typing was sent."), nil
		}
		if element != review.element {
			return state.page(root, cfg, true, "The reviewed element was replaced. No click or typing was sent."), nil
		}
		if after, positionErr := s.position(ctx); positionErr != nil || after != current {
			s.location = ""
			return state.page(root, cfg, true, "The browser location or window changed while finding the element. No click or typing was sent."), nil
		}
	}
	if latest, ok, err := loadBrowserConfig(root); err != nil || !ok || !cfg.same(latest) {
		return Page{}, errors.New("Browser approval changed before dispatch. The reviewed action was not sent.")
	}
	var preview string
	switch review.op {
	case "review-navigate":
		err = s.call(ctx, http.MethodPost, "/url", map[string]string{"url": review.input}, nil, 128<<10)
	case "review-click":
		err = s.call(ctx, http.MethodPost, "/element/"+element+"/click", struct{}{}, nil, 128<<10)
	case "review-type":
		err = s.call(ctx, http.MethodPost, "/element/"+element+"/value", map[string]string{"text": review.target.Text}, nil, 128<<10)
	case "review-capture":
		var encoded string
		err = s.call(ctx, http.MethodGet, "/screenshot", nil, &encoded, 2<<20)
		if err == nil {
			preview, err = browserPreview(encoded)
		}
		if err != nil {
			return state.page(root, cfg, true, "Could not capture a bounded screenshot preview: " + err.Error()), nil
		}
	}
	if err != nil {
		s.location = ""
		return state.page(root, cfg, true, err.Error() + " The browser action may have taken effect and was not retried. Inspect or close the session."), nil
	}
	loc, err := s.position(ctx)
	if err != nil || preview != "" && loc != current {
		s.location = ""
		return state.page(root, cfg, true, "WebDriver acknowledged the action, but the resulting page could not be verified. Inspect or close the session."), nil
	}
	s.location = loc
	if preview != "" {
		return state.page(root, cfg, true, "Viewport screenshot (text preview):\n\n"+preview), nil
	}
	return state.page(root, cfg, true, "WebDriver completed the reviewed action."), nil
}

func (state *omtBrowserState) start(ctx context.Context, root *os.Root, cfg browserConfig) (Page, error) {
	options := map[string]string{"chrome": "goog:chromeOptions", "firefox": "moz:firefoxOptions"}
	arg := "--headless"
	if cfg.Browser == "firefox" {
		arg = "-headless"
	}
	capabilities := map[string]any{
		"browserName": cfg.Browser, "pageLoadStrategy": "eager",
		"timeouts": map[string]int{"implicit": 0, "pageLoad": 8000, "script": 1000},
		options[cfg.Browser]: map[string][]string{"args": {arg}},
	}
	var result struct { ID string `json:"sessionId"` }
	s := &omtBrowserSession{cfg: cfg}
	err := s.call(ctx, http.MethodPost, "", map[string]any{"capabilities": map[string]any{"alwaysMatch": capabilities}}, &result, 128<<10)
	if err != nil || !validBrowserID(result.ID) {
		// A disconnected create can leave an orphan; never retry it implicitly.
		state.blockedUntil = time.Now().Add(browserLifetime)
		return Page{}, errors.New("Could not verify browser creation. The service may have created a session; TukTuk will not start another until the service lifetime expires.")
	}
	s.id, s.deadline = result.ID, time.Now().Add(browserLifetime)
	state.session = s
	s.window, err = s.onlyWindow(ctx)
	if err == nil {
		s.location, err = s.position(ctx)
	}
	if err != nil || !browserBlank(s.location) {
		if !state.close() {
			return Page{}, errors.New("WebDriver did not provide a fresh, single-window browser and cleanup could not be confirmed. The service must expire the session.")
		}
		return Page{}, errors.New("WebDriver did not provide a fresh, single-window browser. The session was closed.")
	}
	s.timer = time.AfterFunc(time.Until(s.deadline), func() {
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.session == s {
			state.close()
		}
	})
	return state.page(root, cfg, true, "Disposable browser created. Navigate to an approved URL."), nil
}

func (state *omtBrowserState) inspect(parent context.Context, root *os.Root, cfg browserConfig) Page {
	state.revision++
	state.pending, state.receipt = nil, nil
	ctx, cancel := state.requestContext(parent)
	defer cancel()
	s := state.session
	loc, err := s.position(ctx)
	if err != nil {
		s.location = ""
		return state.page(root, cfg, true, err.Error())
	}
	s.location = loc
	if browserBlank(loc) {
		return state.page(root, cfg, true, "The disposable browser is blank. Navigate to an approved URL.")
	}
	var title, text string
	err = s.call(ctx, http.MethodGet, "/title", nil, &title, 128<<10)
	if err == nil {
		var element string
		element, err = s.find(ctx, "body")
		if err == nil {
			err = s.call(ctx, http.MethodGet, "/element/"+element+"/text", nil, &text, 128<<10)
		}
	}
	if err != nil {
		return state.page(root, cfg, true, "Could not inspect rendered text: "+err.Error())
	}
	if after, err := s.position(ctx); err != nil || after != loc {
		s.location = ""
		return state.page(root, cfg, true, "The page changed while reading it. Inspect again or close the session.")
	}
	preview := "Untrusted rendered page: " + s.text(title, 256) + "\n" + s.text(loc, 1536) + "\n\n" + s.text(text, 10<<10)
	page := state.page(root, cfg, true, preview)
	page.Context = preview
	return page
}

// Revoke local access first, even if the service cannot be reached. Teardown
// uses only the original service and never consults a replacement endpoint.
func (state *omtBrowserState) close() bool {
	s := state.session
	state.session, state.pending, state.receipt = nil, nil, nil
	state.revision++
	if s.timer != nil {
		s.timer.Stop()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.call(ctx, http.MethodDelete, "", nil, nil, 128<<10); err != nil {
		state.blockedUntil = s.deadline
		return false
	}
	return true
}

func browserBlank(loc string) bool { return loc == "about:blank" || loc == "data:," }

func validBrowserID(id string) bool { return id != "." && id != ".." && mcpName.MatchString(id) }

func (s *omtBrowserSession) onlyWindow(ctx context.Context) (string, error) {
	var windows []string
	if err := s.call(ctx, http.MethodGet, "/window/handles", nil, &windows, 128<<10); err != nil {
		return "", err
	}
	if len(windows) != 1 || !validBrowserID(windows[0]) {
		return "", errors.New("WebDriver does not report exactly one disposable browser window. Close the session.")
	}
	return windows[0], nil
}

func (s *omtBrowserSession) position(ctx context.Context) (string, error) {
	window, err := s.onlyWindow(ctx)
	if err != nil {
		return "", err
	}
	if window != s.window {
		return "", errors.New("WebDriver reported a different browser window. Close the session.")
	}
	var loc string
	if err := s.call(ctx, http.MethodGet, "/url", nil, &loc, 128<<10); err != nil {
		return "", err
	}
	if !browserBlank(loc) && !s.cfg.approves(loc) {
		return "", errors.New("The browser reported a location outside approved origins. Its content was not read.")
	}
	return loc, nil
}

func (s *omtBrowserSession) find(ctx context.Context, selector string) (string, error) {
	var elements []struct { ID string `json:"element-6066-11e4-a52e-4f735466cecf"` }
	if err := s.call(ctx, http.MethodPost, "/elements", map[string]string{"using": "css selector", "value": selector}, &elements, 128<<10); err != nil {
		return "", err
	}
	if len(elements) != 1 || !validBrowserID(elements[0].ID) {
		return "", errors.New("The CSS selector did not match exactly one usable element.")
	}
	return elements[0].ID, nil
}

func (s *omtBrowserSession) call(ctx context.Context, method, path string, input, output any, limit int64) error {
	var body []byte
	if input != nil {
		var err error
		body, err = json.Marshal(input)
		if err != nil {
			return errors.New("Could not encode WebDriver request.")
		}
	}
	endpoint := strings.TrimRight(s.cfg.Endpoint, "/") + "/session"
	if s.id != "" {
		endpoint += "/" + s.id
	}
	resp, err := connectedRequest(ctx, method, endpoint+path, s.cfg.Token, "application/json", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return errors.New("Could not read a bounded WebDriver response.")
	}
	var envelope struct { Value jsontext.Value `json:"value"` }
	if connectedMedia(resp) != "application/json" || json.Unmarshal(data, &envelope) != nil || len(envelope.Value) == 0 {
		return errors.New("WebDriver returned an invalid protocol response.")
	}
	if output == nil && envelope.Value.Kind() != 'n' || output != nil && (envelope.Value.Kind() == 'n' || json.Unmarshal(envelope.Value, output) != nil) {
		return errors.New("WebDriver returned an unexpected result.")
	}
	return nil
}

func (s *omtBrowserSession) text(value string, limit int) string {
	return connectedText(value, limit, s.cfg.Token, s.id, s.window)
}

func browserPreview(encoded string) (string, error) {
	bad := errors.New("screenshot was not a PNG within the viewport limits")
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", bad
	}
	bounds, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || bounds.Width <= 0 || bounds.Height <= 0 || bounds.Width > 1920 || bounds.Height > 1200 {
		return "", bad
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return "", bad
	}
	const shades = "@#*+=-:. "
	w, h := min(56, bounds.Width), min(22, bounds.Height)
	var preview strings.Builder
	fmt.Fprintf(&preview, "%d × %d PNG, %d bytes\n", bounds.Width, bounds.Height, len(data))
	for y := range h {
		for x := range w {
			var sum, count uint64
			for py := y*bounds.Height/h; py < (y+1)*bounds.Height/h; py++ {
				for px := x*bounds.Width/w; px < (x+1)*bounds.Width/w; px++ {
					r, g, b, a := img.At(px, py).RGBA()
					sum += uint64((r*299+g*587+b*114)/1000 + 65535 - a)
					count++
				}
			}
			preview.WriteByte(shades[(sum/count)*uint64(len(shades)-1)/65535])
		}
		preview.WriteByte('\n')
	}
	return preview.String(), nil
}
