package builtin

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"tuktuk/internal/home"
)

var searchPlugin = Plugin{
	ID: "omt-search", Title: "Web search and retrieval", Permission: "network:approved-web-endpoints",
	Description: "Send a query to an owner-approved SearXNG endpoint, or preview a document from an exact owner-approved URL. No redirects or automatic retrieval.",
	Open: openWebSearch,
}

const webSearchSetup = `Create omt-search.json in the TukTuk home (owner only, mode 0600 or 0400):

{
  "providers": {"local": {"url": "http://127.0.0.1:8888/search"}},
  "sources": {"manual": "https://example.org/manual.txt"}
}

Enable JSON output on the SearXNG service. An optional provider "token" is sent as a bearer credential to that provider only. Queries go to the selected provider, which may share them with its configured search engines. Do not search for secrets.

Use HTTPS or loopback IP HTTP for both providers and sources. Named sources grant retrieval of exact URLs, not a domain or path prefix. Retrieval sends an unauthenticated GET, does not follow redirects, and shows bounded UTF-8 text (HTML is shown as source). No search result is opened automatically. Use the isolated Browser plugin for rendered pages.`

type webSearchProvider struct {
	URL   string `json:"url"`
	Token string `json:"token,omitempty"`
}

type webSearchConfig struct {
	Providers map[string]webSearchProvider `json:"providers"`
	Sources map[string]string `json:"sources"`
}

func loadWebSearch(root *os.Root) (webSearchConfig, error) {
	var cfg webSearchConfig
	_, err := readConnectedConfig(root, "omt-search.json", &cfg)
	if err != nil {
		return cfg, err
	}
	if len(cfg.Providers) > 16 || len(cfg.Sources) > 32 {
		return cfg, errors.New("omt-search.json supports up to 16 providers and 32 named sources.")
	}
	for name, provider := range cfg.Providers {
		u, err := url.Parse(provider.URL)
		if !connectedName(name) || err != nil || !mcpEndpointOK(provider.URL) || u.RawQuery != "" || u.ForceQuery || !connectedTokenOK(provider.Token) {
			return cfg, errors.New("Invalid search provider in omt-search.json: use a named HTTPS or loopback HTTP endpoint without query, credentials, or fragment, and an optional bearer token.")
		}
	}
	for name, endpoint := range cfg.Sources {
		if !connectedName(name) || !mcpEndpointOK(endpoint) {
			return cfg, errors.New("Invalid source in omt-search.json: use a named HTTPS or loopback HTTP URL without credentials or fragment.")
		}
	}
	return cfg, nil
}

func openWebSearch(ctx context.Context, host Host, req Request) (Page, error) {
	if len(req.Key) > 150 || (req.Op != "search" && req.Input != "") {
		return Page{}, ErrInvalid
	}
	cfg, err := loadWebSearch(host.Root)
	if err != nil {
		return Page{}, err
	}
	switch req.Op {
	case "open":
		if req.Key != "" {
			return Page{}, ErrInvalid
		}
		page := Page{Text: webSearchSetup}
		var destinations strings.Builder
		for _, name := range sortedConnectedNames(cfg.Providers) {
			provider := cfg.Providers[name]
			fmt.Fprintf(&destinations, "\nSearch %s: %s", name, connectedText(connectedDestination(provider.URL, provider.Token), 512))
			page.Actions = append(page.Actions, Action{Label: "Search " + name, Op: "search", Key: connectedSelection(host.Root, "web-search", name, provider), Prompt: "Search query to send to " + name})
		}
		for _, name := range sortedConnectedNames(cfg.Sources) {
			endpoint := cfg.Sources[name]
			fmt.Fprintf(&destinations, "\nRetrieve %s: %s", name, connectedText(connectedDestination(endpoint, ""), 512))
			page.Actions = append(page.Actions, webRetrieveAction(host.Root, name, endpoint))
		}
		if destinations.Len() != 0 {
			page.Text = "Operator-approved destinations:" + destinations.String() + "\n\n" + page.Text
		}
		return page, nil
	case "search":
		name, _, _ := strings.Cut(req.Key, ":")
		provider, ok := cfg.Providers[name]
		if !ok || !connectedMatches(req.Key, host.Root, "web-search", name, provider) {
			return Page{}, errors.New("Search provider approval changed. Reload the plugin and select a provider again.")
		}
		query := strings.TrimSpace(req.Input)
		if len(req.Input) > 1024 || query == "" || !utf8.ValidString(query) || strings.IndexFunc(query, unicode.IsControl) >= 0 {
			return Page{}, errors.New("Enter a single non-empty search query of at most 1024 bytes.")
		}
		return searchSearXNG(ctx, host.Root, name, provider, cfg.Sources, query)
	case "retrieve":
		name, _, _ := strings.Cut(req.Key, ":")
		endpoint, ok := cfg.Sources[name]
		if !ok || !connectedMatches(req.Key, host.Root, "web-retrieve", name, endpoint) {
			return Page{}, errors.New("Source approval changed. Reload the plugin and select a source again.")
		}
		return retrieveWebSource(ctx, name, endpoint)
	default:
		return Page{}, ErrInvalid
	}
}

func webRetrieveAction(root *os.Root, name, endpoint string) Action {
	return Action{Label: "Retrieve " + name, Op: "retrieve", Key: connectedSelection(root, "web-retrieve", name, endpoint)}
}

func searchSearXNG(ctx context.Context, root *os.Root, name string, provider webSearchProvider, sources map[string]string, query string) (Page, error) {
	u, _ := url.Parse(provider.URL)
	u.RawQuery = url.Values{"q": {query}, "format": {"json"}}.Encode()
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	resp, err := connectedRequest(ctx, http.MethodGet, u.String(), provider.Token, "application/json", nil)
	if err != nil {
		return Page{}, err
	}
	defer resp.Body.Close()
	if connectedMedia(resp) != "application/json" {
		return Page{}, errors.New("Search provider did not return JSON. Check that SearXNG JSON output is enabled.")
	}
	const max = 256 << 10
	var results struct {
		Results []struct {
			Title string `json:"title"`
			URL string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil || len(data) > max {
		return Page{}, errors.New("Could not read search results within the 256 KiB response limit.")
	}
	if json.Unmarshal(data, &results) != nil || results.Results == nil {
		return Page{}, errors.New("Search provider returned invalid SearXNG results.")
	}
	again := Action{Label: "Search again", Op: "search", Key: connectedSelection(root, "web-search", name, provider), Prompt: "Search query to send to " + name}
	if len(results.Results) == 0 {
		return Page{Text: "No results from " + name + ".", Actions: []Action{again}}, nil
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Search results from %s (untrusted provider content):\n", name)
	page := Page{}
	shownSources := make(map[string]bool)
	sourceNames := sortedConnectedNames(sources)
	for i, result := range results.Results[:min(10,len(results.Results))] {
		displayURL := result.URL
		for _, source := range sourceNames {
			if endpoint := sources[source]; endpoint == result.URL {
				displayURL, _, _ = strings.Cut(displayURL, "?")
				if !shownSources[source] {
					page.Actions = append(page.Actions, webRetrieveAction(root, source, endpoint))
					shownSources[source] = true
				}
			}
		}
		fmt.Fprintf(&text, "\n%d. %s\n%s\n%s\n", i+1, connectedText(result.Title, 256, provider.Token), connectedText(displayURL, 512, provider.Token), connectedText(result.Content, 768, provider.Token))
	}
	if len(results.Results) > 10 {
		text.WriteString("\n[Showing the first 10 results.]\n")
	}
	page.Text = text.String()
	page.Actions = append(page.Actions, again)
	return page, nil
}

func retrieveWebSource(ctx context.Context, name, endpoint string) (Page, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	resp, err := connectedRequest(ctx, http.MethodGet, endpoint, "", "text/*, application/json, application/xml", nil)
	if err != nil {
		return Page{}, err
	}
	defer resp.Body.Close()
	media, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	charset := strings.ToLower(params["charset"])
	if err != nil || (!strings.HasPrefix(media, "text/") && media != "application/json" && media != "application/xml") || (charset != "" && charset != "utf-8" && charset != "us-ascii") {
		return Page{}, errors.New("The source did not return supported UTF-8 text, JSON, or XML.")
	}
	const max = 12 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return Page{}, errors.New("Could not read the document preview.")
	}
	text, truncated := mcpSafeText(string(data), max)
	if truncated {
		text += "\n[Preview truncated.]"
	}
	heading := "Untrusted document from " + name + " (" + connectedDestination(endpoint, "") + ")"
	if media == "text/html" {
		heading += " — HTML source"
	}
	preview := heading + "\n\n" + text
	return Page{Text: preview, Context: preview}, nil
}

// The connected modules only dial owner-configured service URLs; ambient proxy
// settings and redirects cannot retarget their HTTP requests or credentials.
var connectedHTTP = &http.Client{
	Transport: &http.Transport{
		DialContext: (&net.Dialer{Timeout: 4 * time.Second}).DialContext,
		DisableKeepAlives: true,
		DisableCompression: true,
		MaxResponseHeaderBytes: 32 << 10,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func connectedRequest(ctx context.Context, method, endpoint, token, accept string, payload []byte) (*http.Response, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, errors.New("Invalid connected service request.")
	}
	req.GetBody = nil
	req.Header.Set("Accept", accept)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer " + token)
	}
	resp, err := connectedHTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("The connected request timed out or was cancelled.")
		}
		return nil, errors.New("Could not contact the connected service. Check its address and TLS certificate.")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || resp.StatusCode == http.StatusPartialContent {
		resp.Body.Close()
		return nil, fmt.Errorf("Connected service returned HTTP %d; redirects are not followed.", resp.StatusCode)
	}
	return resp, nil
}

func connectedMedia(resp *http.Response) string {
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return media
}

func readConnectedConfig(root *os.Root, file string, dst any) (bool, error) {
	data, err := home.ReadPrivateConfig(root, file)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("Cannot read %s: use a regular file owned by the TukTuk owner with mode 0600 or 0400 (maximum 64 KiB).", file)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, dst, json.RejectUnknownMembers(true)) != nil {
		return false, fmt.Errorf("Invalid %s configuration.", file)
	}
	return true, nil
}

func sortedConnectedNames[V any](entries map[string]V) []string {
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func connectedName(name string) bool { return len(name) <= 64 && mcpName.MatchString(name) }

func connectedTokenOK(token string) bool {
	return len(token) <= 8192 && (token == "" || mcpBearer.MatchString(token))
}

func connectedDestination(endpoint, token string) string {
	value, _, query := strings.Cut(endpoint, "?")
	if query {
		value += " (query hidden)"
	}
	return connectedText(value, 1536, token)
}

func connectedText(text string, limit int, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	shown, truncated := mcpSafeText(text, limit)
	if truncated {
		shown += "…"
	}
	return shown
}

var connectedSeal = rand.Text()

func connectedSelection(root *os.Root, op, name string, settings any) string {
	mac := hmac.New(sha256.New, []byte(connectedSeal))
	fmt.Fprintf(mac, "%p\x00%s\x00%s\x00", root, op, name)
	data, _ := json.Marshal(settings)
	mac.Write(data)
	return name + ":" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func connectedMatches(key string, root *os.Root, op, name string, settings any) bool {
	return hmac.Equal([]byte(key), []byte(connectedSelection(root, op, name, settings)))
}
