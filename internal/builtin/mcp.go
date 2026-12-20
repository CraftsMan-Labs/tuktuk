package builtin

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"tuktuk/internal/home"
)

const (
	mcpVersion      = "2025-11-25"
	mcpBudget       = 15 * time.Second
	mcpWireLimit    = 256 << 10
	mcpInputLimit   = 16 << 10
	mcpDisplayLimit = 56 << 10
)

var mcpPlugin = Plugin{
	ID: "mcp", Title: "MCP", Permission: "network:mcp",
	Description: "Connect to owner-approved MCP servers, inspect allowlisted tools, and call a tool after reviewing and confirming its JSON arguments.",
	Open:        openMCP,
	SetEnabled: func(host Host, enabled bool) {
		if !enabled {
			mcpPending.Lock()
			for key, review := range mcpPending.entries {
				if review.root == host.Root {
					delete(mcpPending.entries, key)
				}
			}
			mcpPending.Unlock()
		}
	},
}

const mcpSetup = `No MCP servers are configured. Create mcp.json in the TukTuk home with mode 0600:

{
  "servers": {
    "example": {
      "url": "http://127.0.0.1:8123/mcp",
      "tools": ["echo"]
    }
  }
}

Use a Streamable HTTP endpoint. HTTPS is required except for loopback IPs. Add an optional "token" for bearer authentication. Only listed tools can be used.`

type mcpServer struct {
	URL   string   `json:"url"`
	Tools []string `json:"tools"`
	Token string   `json:"token,omitempty"`
}

var (
	mcpName    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	mcpBearer  = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
	mcpChanged = errors.New("MCP configuration changed. Reopen MCP and select the server and tool again.")
	mcpSeal    = rand.Text()
)

func loadMCP(root *os.Root) (map[string]mcpServer, error) {
	data, err := home.ReadPrivateConfig(root, "mcp.json")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("Cannot read private mcp.json. Use a regular file owned by the TukTuk owner with mode 0600 or 0400 (maximum 64 KiB).")
	}
	var cfg struct {
		Servers map[string]mcpServer `json:"servers"`
	}
	if json.Unmarshal(data, &cfg, json.RejectUnknownMembers(true)) != nil || cfg.Servers == nil || len(cfg.Servers) > 32 {
		return nil, errors.New("Invalid mcp.json: expected a servers object with up to 32 named servers.")
	}
	for name, server := range cfg.Servers {
		if !mcpName.MatchString(name) || len(name) > 64 {
			return nil, errors.New("Invalid MCP server name in mcp.json: use 1–64 letters, digits, dots, hyphens or underscores.")
		}
		if !mcpEndpointOK(server.URL) {
			return nil, fmt.Errorf("Invalid URL for MCP server %s: use HTTPS or loopback IP HTTP, with no user information or fragment.", name)
		}
		if len(server.Token) > 8192 || server.Token != "" && !mcpBearer.MatchString(server.Token) {
			return nil, fmt.Errorf("Invalid bearer token for MCP server %s.", name)
		}
		if len(server.Tools) < 1 || len(server.Tools) > 100 {
			return nil, fmt.Errorf("MCP server %s must allowlist 1–100 tools.", name)
		}
		seen := make(map[string]bool, len(server.Tools))
		for _, tool := range server.Tools {
			if !mcpName.MatchString(tool) || seen[tool] {
				return nil, fmt.Errorf("Invalid or repeated tool name in the allowlist for MCP server %s.", name)
			}
			seen[tool] = true
		}
	}
	return cfg.Servers, nil
}

func mcpEndpointOK(endpoint string) bool {
	if len(endpoint) > 1536 || strings.ContainsRune(endpoint, '#') || strings.IndexFunc(endpoint, func(r rune) bool { return r <= ' ' || r >= 0x7f }) >= 0 {
		return false
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Opaque != "" || u.User != nil || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		p, err := strconv.ParseUint(port, 10, 16)
		if err != nil || p == 0 {
			return false
		}
	}
	if u.Scheme == "https" {
		return true
	}
	ip, err := netip.ParseAddr(u.Hostname())
	return u.Scheme == "http" && err == nil && ip.Zone() == "" && ip.IsLoopback()
}

func (s mcpServer) destination() string {
	endpoint, _, query := strings.Cut(s.URL, "?")
	if query {
		return endpoint + " (query hidden)"
	}
	return endpoint
}

// Signed selections bind a traversal stage and tool to the exact approved server
// settings. The opaque signature does not expose token hashes to the client.
func (s mcpServer) selection(root *os.Root, op, name, tool string) string {
	settings, _ := json.Marshal(s)
	fields := name + ":" + tool
	mac := hmac.New(sha256.New, []byte(mcpSeal))
	fmt.Fprintf(mac, "%p\x00%s\x00%s\x00", root, op, fields)
	mac.Write(settings)
	return fields + ":" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

type mcpReview struct {
	root     *os.Root
	key      string
	args     jsontext.Value
	deadline time.Time
}

var mcpPending = struct {
	sync.Mutex
	entries map[string]mcpReview
}{entries: make(map[string]mcpReview)}

func rememberMCP(review mcpReview) (string, error) {
	mcpPending.Lock()
	defer mcpPending.Unlock()
	now := time.Now()
	for key, entry := range mcpPending.entries {
		if !now.Before(entry.deadline) {
			delete(mcpPending.entries, key)
		}
	}
	if len(mcpPending.entries) >= 64 {
		return "", errors.New("Too many pending MCP reviews. Let an existing review expire, or confirm it first.")
	}
	key := rand.Text()
	review.deadline = now.Add(3 * time.Minute)
	mcpPending.entries[key] = review
	return key, nil
}

func takeMCP(root *os.Root, key string) (mcpReview, bool) {
	mcpPending.Lock()
	defer mcpPending.Unlock()
	review := mcpPending.entries[key]
	if review.root != root {
		return mcpReview{}, false
	}
	delete(mcpPending.entries, key)
	return review, time.Now().Before(review.deadline)
}

func selectedMCP(root *os.Root, servers map[string]mcpServer, op, key string) (name, tool string, server mcpServer, ok bool) {
	name, rest, _ := strings.Cut(key, ":")
	tool, _, _ = strings.Cut(rest, ":")
	server, ok = servers[name]
	if !ok || (op == "browse" && tool != "") || (op != "browse" && !slices.Contains(server.Tools, tool)) {
		return name, tool, server, false
	}
	return name, tool, server, hmac.Equal([]byte(key), []byte(server.selection(root, op, name, tool)))
}

func openMCP(ctx context.Context, host Host, req Request) (Page, error) {
	root := host.Root
	if (req.Op != "review" && req.Input != "") || len(req.Key) > 2048 || (req.Op == "open" && req.Key != "") {
		return Page{}, errors.New("Invalid MCP action input.")
	}
	if req.Op == "call" {
		review, ok := takeMCP(root, req.Key)
		if !ok {
			return Page{}, errors.New("This MCP review is expired, already used, or invalid. Review the arguments again before calling.")
		}
		return callMCP(ctx, root, review)
	}
	servers, err := loadMCP(root)
	if err != nil {
		return Page{}, err
	}
	if req.Op == "open" {
		if len(servers) == 0 {
			return Page{Text: mcpSetup}, nil
		}
		names := make([]string, 0, len(servers))
		for name := range servers {
			names = append(names, name)
		}
		sort.Strings(names)
		page := Page{Text: "Select an approved MCP server to discover its allowlisted tools."}
		for _, name := range names {
			page.Actions = append(page.Actions, Action{Label: "Browse " + name, Op: "browse", Key: servers[name].selection(root, "browse", name, "")})
		}
		return page, nil
	}
	if req.Op != "browse" && req.Op != "inspect" && req.Op != "review" {
		return Page{}, errors.New("Unknown MCP action.")
	}
	name, tool, server, ok := selectedMCP(root, servers, req.Op, req.Key)
	if !ok {
		return Page{}, mcpChanged
	}
	heading := "MCP server: " + name + " — " + server.destination()
	if req.Op == "review" {
		if len(req.Input) > mcpInputLimit {
			return Page{}, errors.New("MCP arguments exceed the 16 KiB limit.")
		}
		args := jsontext.Value(strings.Trim(req.Input, " \t\r\n"))
		if args.Kind() != '{' || !args.IsValid() {
			return Page{}, errors.New("Enter one JSON object (up to 16 KiB, no duplicate property names). Use {} for no arguments.")
		}
		shown, truncated := mcpSafeText(string(args), mcpDisplayLimit)
		if truncated {
			return Page{}, errors.New("The arguments are too large to display for review. Shorten them and try again.")
		}
		key, err := rememberMCP(mcpReview{root: root, key: req.Key, args: args})
		if err != nil {
			return Page{}, err
		}
		return Page{Text: heading + "\nTool: " + tool + "\n\nReview these JSON arguments before sending them:\n\n" + shown,
			Actions: []Action{{Label: "Call " + tool, Op: "call", Key: key, Confirm: "Send the reviewed JSON to " + name + " and call " + tool + "? The tool may make external changes."}}}, nil
	}
	return discoverMCP(ctx, root, server, name, tool, heading)
}

func callMCP(ctx context.Context, root *os.Root, review mcpReview) (Page, error) {
	servers, err := loadMCP(root)
	if err != nil {
		return Page{}, err
	}
	name, tool, server, ok := selectedMCP(root, servers, "review", review.key)
	if !ok {
		return Page{}, mcpChanged
	}
	ctx, cancel := context.WithTimeout(ctx, mcpBudget)
	defer cancel()
	s := newMCPSession(server)
	defer s.close(ctx)
	if err := s.initialize(ctx); err != nil {
		return Page{}, fmt.Errorf("Could not initialize MCP server %s: %w", name, err)
	}
	// Recheck approval after initialization. The connection still uses the
	// original settings, so concurrent config edits cannot retarget the call.
	servers, err = loadMCP(root)
	if err != nil {
		return Page{}, err
	}
	if _, _, _, ok := selectedMCP(root, servers, "review", review.key); !ok {
		return Page{}, mcpChanged
	}
	params := struct {
		Name      string         `json:"name"`
		Arguments jsontext.Value `json:"arguments"`
	}{tool, review.args}
	result, _, err := s.post(ctx, "tools/call", params)
	if err != nil {
		return Page{}, fmt.Errorf("MCP call did not return a usable result: %w. The tool may have run; the call was not retried.", err)
	}
	var status struct {
		IsError bool `json:"isError"`
	}
	if result.Kind() != '{' || json.Unmarshal(result, &status) != nil {
		return Page{}, errors.New("MCP returned an invalid tool result. The tool may have run; the call was not retried.")
	}
	heading := "Result from " + name + " / " + tool
	if status.IsError {
		heading = "Tool reported an error: " + name + " / " + tool
	}
	return Page{Text: heading + "\n\n" + s.render(string(result), mcpDisplayLimit)}, nil
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema jsontext.Value `json:"inputSchema"`
}

func discoverMCP(ctx context.Context, root *os.Root, server mcpServer, name, tool, heading string) (Page, error) {
	ctx, cancel := context.WithTimeout(ctx, mcpBudget)
	defer cancel()
	s := newMCPSession(server)
	defer s.close(ctx)
	if err := s.initialize(ctx); err != nil {
		return Page{}, fmt.Errorf("Could not initialize MCP server %s: %w", name, err)
	}
	allowed := make(map[string]bool, len(server.Tools))
	for _, name := range server.Tools {
		if tool == "" || name == tool {
			allowed[name] = true
		}
	}
	page := Page{Text: heading + "\n\nSelect a discovered tool to inspect its argument schema."}
	var cursor string
	seen := make(map[string]bool)
	for range 16 {
		params := struct {
			Cursor string `json:"cursor,omitempty"`
		}{cursor}
		result, _, err := s.post(ctx, "tools/list", params)
		if err != nil {
			return Page{}, fmt.Errorf("Could not list MCP tools on %s: %w", name, err)
		}
		var listing struct {
			Tools []mcpTool `json:"tools"`
			Next  string    `json:"nextCursor"`
		}
		if json.Unmarshal(result, &listing) != nil || listing.Tools == nil {
			return Page{}, errors.New("MCP server returned an invalid tool list.")
		}
		for _, candidate := range listing.Tools {
			if !allowed[candidate.Name] {
				continue
			}
			if tool != "" {
				if candidate.InputSchema.Kind() != '{' {
					return Page{}, errors.New("The MCP tool did not publish a JSON argument schema.")
				}
				text := heading + "\nTool: " + tool + "\n\n"
				if candidate.Description != "" {
					text += s.render(candidate.Description, 4096) + "\n\n"
				}
				text += "Argument schema:\n\n" + s.render(string(candidate.InputSchema), mcpDisplayLimit)
				return Page{Text: text, Actions: []Action{{Label: "Review arguments", Op: "review", Key: server.selection(root, "review", name, tool), Prompt: "JSON arguments (use {} for no arguments)"}}}, nil
			}
			page.Actions = append(page.Actions, Action{Label: "Inspect " + candidate.Name, Op: "inspect", Key: server.selection(root, "inspect", name, candidate.Name)})
			delete(allowed, candidate.Name)
		}
		if listing.Next == "" || len(allowed) == 0 {
			if len(page.Actions) == 0 {
				page.Text = heading + "\n\nNo matching allowlisted tools were discovered. Check the tool names in mcp.json and on the server."
			}
			slices.SortFunc(page.Actions, func(a, b Action) int { return strings.Compare(a.Label, b.Label) })
			return page, nil
		}
		if len(listing.Next) > 4096 || seen[listing.Next] {
			return Page{}, errors.New("MCP server returned an invalid tool-list cursor.")
		}
		cursor = listing.Next
		seen[cursor] = true
	}
	return Page{}, errors.New("The MCP tool list exceeded the 16-page discovery limit.")
}

type mcpSession struct {
	server   mcpServer
	client   *http.Client
	version  string
	id       string
	sequence int
}

func newMCPSession(server mcpServer) *mcpSession {
	protocols := &http.Protocols{}
	protocols.SetHTTP1(true)
	return &mcpSession{server: server, client: &http.Client{
		Transport: &http.Transport{
			DialContext:            (&net.Dialer{Timeout: 4 * time.Second}).DialContext,
			Protocols:              protocols,
			DisableKeepAlives:      true, // No pooled connection on which to retry a POST.
			DisableCompression:     true,
			MaxResponseHeaderBytes: 32 << 10,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (s *mcpSession) request(ctx context.Context, method string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.server.URL, body)
	if err != nil {
		return nil, errors.New("invalid HTTP request")
	}
	req.GetBody = nil
	req.Header.Set("Accept", "application/json, text/event-stream")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.server.Token != "" {
		req.Header.Set("Authorization", "Bearer "+s.server.Token)
	}
	if s.version != "" {
		req.Header.Set("MCP-Protocol-Version", s.version)
	}
	if s.id != "" {
		req.Header.Set("MCP-Session-Id", s.id)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("HTTP request timed out or was cancelled")
		}
		return nil, errors.New("HTTP connection failed; check the endpoint and TLS certificate")
	}
	return resp, nil
}

func (s *mcpSession) initialize(ctx context.Context) error {
	params := map[string]any{"protocolVersion": mcpVersion, "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "TukTuk", "version": "1.0"}}
	result, headers, err := s.post(ctx, "initialize", params)
	if err != nil {
		return err
	}
	var init struct {
		Version      string `json:"protocolVersion"`
		Capabilities struct {
			Tools *struct{} `json:"tools"`
		} `json:"capabilities"`
	}
	if json.Unmarshal(result, &init) != nil {
		return errors.New("invalid initialization result")
	}
	switch init.Version {
	case "2025-03-26", "2025-06-18", mcpVersion:
		s.version = init.Version
	default:
		return errors.New("server uses an unsupported MCP protocol version")
	}
	if values := headers.Values("MCP-Session-Id"); len(values) != 0 {
		if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 1024 || strings.IndexFunc(values[0], func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
			return errors.New("server returned an invalid MCP session ID")
		}
		s.id = values[0]
	}
	if init.Capabilities.Tools == nil {
		return errors.New("server does not advertise MCP tools")
	}
	_, _, err = s.post(ctx, "notifications/initialized", nil)
	return err
}

func (s *mcpSession) close(ctx context.Context) {
	if s.id == "" || ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if resp, err := s.request(ctx, http.MethodDelete, nil); err == nil {
		resp.Body.Close()
	}
}

type mcpReply struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      jsontext.Value `json:"id"`
	Method  string         `json:"method"`
	Result  jsontext.Value `json:"result"`
	Error   jsontext.Value `json:"error"`
}

func (s *mcpSession) post(ctx context.Context, method string, params any) (jsontext.Value, http.Header, error) {
	id := 0
	if params != nil {
		s.sequence++
		id = s.sequence
	}
	message := struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		ID      int    `json:"id,omitzero"`
		Params  any    `json:"params,omitzero"`
	}{"2.0", method, id, params}
	body, err := json.Marshal(message)
	if err != nil {
		return nil, nil, errors.New("could not encode MCP request")
	}
	resp, err := s.request(ctx, http.MethodPost, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if id == 0 && resp.StatusCode == http.StatusAccepted {
		return nil, nil, nil
	}
	if id == 0 || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	reader := &io.LimitedReader{R: resp.Body, N: mcpWireLimit + 1}
	var reply mcpReply
	var found bool
	expected := strconv.Itoa(id)
	switch media {
	case "application/json":
		data, err := io.ReadAll(reader)
		if err != nil {
			return nil, nil, errors.New("could not read MCP response")
		}
		found = json.Unmarshal(data, &reply) == nil && string(reply.ID) == expected && reply.Method == ""
	case "text/event-stream":
		reply, found = readMCPSSE(reader, expected)
	default:
		return nil, nil, errors.New("MCP response was not JSON or an event stream")
	}
	if reader.N == 0 {
		return nil, nil, errors.New("MCP response exceeded the 256 KiB limit")
	}
	if !found || reply.JSONRPC != "2.0" || (len(reply.Result) == 0) == (len(reply.Error) == 0) {
		return nil, nil, errors.New("no valid matching MCP response")
	}
	if len(reply.Error) != 0 {
		return nil, nil, errors.New("server returned an MCP protocol error")
	}
	return reply.Result, resp.Header, nil
}

func readMCPSSE(reader io.Reader, id string) (mcpReply, bool) {
	scan := bufio.NewScanner(reader)
	scan.Buffer(nil, mcpWireLimit+1)
	scan.Split(splitMCPSSELine)
	var event bytes.Buffer
	first := true
	for scan.Scan() {
		line := scan.Bytes()
		if first {
			line = bytes.TrimPrefix(line, []byte("\xef\xbb\xbf"))
			first = false
		}
		if len(line) == 0 {
			if event.Len() != 0 {
				data := event.Bytes()
				var reply mcpReply
				if json.Unmarshal(data, &reply) == nil && reply.Method == "" && string(reply.ID) == id {
					return reply, true
				}
				event.Reset()
			}
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		if bytes.Equal(field, []byte("data")) {
			event.Write(bytes.TrimPrefix(value, []byte(" ")))
			event.WriteByte('\n')
		}
	}
	return mcpReply{}, false
}

func splitMCPSSELine(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		advance := i + 1
		if data[i] == '\r' {
			if advance == len(data) && !atEOF {
				return 0, nil, nil
			}
			if advance < len(data) && data[advance] == '\n' {
				advance++
			}
		}
		return advance, data[:i], nil
	}
	return bufio.ScanLines(data, atEOF)
}

func (s *mcpSession) render(text string, limit int) string {
	for _, secret := range []string{s.server.Token, s.id} {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	shown, truncated := mcpSafeText(text, limit)
	if truncated {
		shown += "\n[Display truncated.]"
	}
	return shown
}

// Treat server and argument text as plain text, never terminal commands or bidi
// overrides. Keep line breaks for inspecting the original JSON formatting.
func mcpSafeText(text string, limit int) (string, bool) {
	var b strings.Builder
	for len(text) != 0 {
		r, n := utf8.DecodeRuneInString(text)
		piece := text[:n]
		text = text[n:]
		switch {
		case r == '\r':
			if strings.HasPrefix(text, "\n") {
				continue
			}
			piece = "\n"
		case r == utf8.RuneError && n == 1:
			piece = "�"
		case r != '\t' && r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)):
			if r > 0xffff {
				a, z := utf16.EncodeRune(r)
				piece = fmt.Sprintf(`\u%04x\u%04x`, a, z)
			} else {
				piece = fmt.Sprintf(`\u%04x`, r)
			}
		}
		if b.Len()+len(piece) > limit {
			return b.String(), true
		}
		b.WriteString(piece)
	}
	return b.String(), false
}
