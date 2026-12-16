package model

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestPrivateAccountConfiguration(t *testing.T) {
	const key = "fixture-private-key"
	for _, tc := range []struct{ name, raw string }{
		{"hostname", `{"accounts":{"lab":{"mode":"local","url":"http://localhost:1234/v1","models":["demo"]}}}`},
		{"remote", `{"accounts":{"lab":{"mode":"local","url":"http://192.0.2.1:1234/v1","models":["demo"]}}}`},
		{"userinfo", `{"accounts":{"lab":{"mode":"local","url":"http://user@127.0.0.1:1234/v1","models":["demo"]}}}`},
		{"query", `{"accounts":{"lab":{"mode":"local","url":"http://127.0.0.1:1234/v1?key=` + key + `","models":["demo"]}}}`},
		{"parent-path", `{"accounts":{"lab":{"mode":"local","url":"http://127.0.0.1:1234/v1/../v1","models":["demo"]}}}`},
		{"cloud-override", `{"profile":"connected","accounts":{"api":{"mode":"api","url":"https://proxy.example/v1","key":"` + key + `","models":["demo"]}}}`},
		{"empty-allowlist", `{"accounts":{"lab":{"mode":"local","url":"http://127.0.0.1:1234/v1","models":[]}}}`},
		{"control-character-key", `{"profile":"connected","accounts":{"api":{"mode":"api","key":"` + key + `\n","models":["demo"]}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := testRoot(t)
			if err := root.WriteFile(configName, []byte(tc.raw), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := List(context.Background(), root); !errors.Is(err, ErrConfig) || strings.Contains(err.Error(), key) {
				t.Fatalf("unusable grant was not safely rejected: %v", err)
			}
		})
	}
	root := testRoot(t)
	if err := root.WriteFile("actual.json", []byte(`{"profile":"local"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("actual.json", configName); err != nil {
		t.Fatal(err)
	}
	if _, err := List(context.Background(), root); !errors.Is(err, ErrConfig) {
		t.Fatalf("linked model config accepted: %v", err)
	}
}

func TestAPIBindingDoesNotReacquireServerRootLock(t *testing.T) {
	root := testRoot(t)
	writeConfig(t, root, config{Profile: "connected", Accounts: map[string]grant{
		"api": {Mode: "api", Key: "fixture", Models: []string{"demo"}},
	}})
	dir, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	s := service{transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return wireResponse(http.StatusOK, localCatalog)
	})}
	result := make(chan []Account, 1)
	go func() {
		list, _ := s.list(context.Background(), root)
		result <- list
	}()
	select {
	case list := <-result:
		if len(list) != 1 || list[0].Status != "ready" || !ValidBinding(list[0].Binding) {
			t.Fatalf("list = %+v", list)
		}
	case <-time.After(2 * time.Second):
		dir.Close()
		<-result
		t.Fatal("API key initialization blocked on the server's home lock")
	}
}

func TestListStopsCloudDiscoveryWhenProfileChanges(t *testing.T) {
	root := testRoot(t)
	c := config{Profile: "connected", Accounts: map[string]grant{
		"a-lab":  {Mode: "local", URL: "http://127.0.0.1:1234/v1", Models: []string{"demo"}},
		"b-api":  {Mode: "api", Key: "fixture", Models: []string{"demo"}},
		"c-plan": {Mode: "chatgpt", Models: []string{"demo"}},
	}}
	writeConfig(t, root, c)
	s := service{
		transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host != "127.0.0.1:1234" {
				t.Fatal("cloud catalog queried after profile changed")
			}
			c.Profile = "local"
			writeConfig(t, root, c)
			return wireResponse(http.StatusOK, localCatalog)
		}),
		token: func(context.Context, *os.Root, string, func() bool) (string, string, error) {
			t.Fatal("session consulted after profile changed")
			return "", "", nil
		},
	}
	list, err := s.list(context.Background(), root)
	if err != nil || len(list) != 3 || list[0].Status != "ready" || list[1].Status != "disabled" || list[2].Status != "disabled" {
		t.Fatalf("list = %+v, %v", list, err)
	}
}

func TestProviderTransportNeverFollowsRedirectsOrRetries(t *testing.T) {
	var trapCalls atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trapCalls.Add(1)
		io.WriteString(w, localTurn)
	}))
	defer trap.Close()
	var posts atomic.Int32
	var drop atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			io.WriteString(w, localCatalog)
		case "/v1/responses":
			posts.Add(1)
			if drop.Load() {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				conn.Close()
				return
			}
			http.Redirect(w, r, trap.URL, http.StatusTemporaryRedirect)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	root := testRoot(t)
	writeConfig(t, root, config{Accounts: map[string]grant{"lab": {Mode: "local", URL: srv.URL + "/v1", Models: []string{"demo"}}}})
	ctx := context.Background()
	accounts, err := List(ctx, root)
	if err != nil || len(accounts) != 1 || accounts[0].Status != "ready" {
		t.Fatalf("list = %+v, %v", accounts, err)
	}
	for range 2 {
		if _, err := Infer(ctx, root, "lab", "demo", "static", accounts[0].Binding); !errors.Is(err, ErrUncertain) {
			t.Fatalf("unconfirmed request: %v", err)
		}
		drop.Store(true)
	}
	if posts.Load() != 2 || trapCalls.Load() != 0 {
		t.Fatalf("dispatched %d requests and followed %d redirects", posts.Load(), trapCalls.Load())
	}
}

func TestProviderTransportIgnoresEnvironmentProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:43123")
	t.Setenv("NO_PROXY", "")
	transport := newTransport()
	dialed := make(chan string, 1)
	transport.DialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed <- addr
		return nil, errors.New("deliberate stop before connecting")
	}
	s := service{transport: transport}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, _, err := s.catalog(ctx, grant{Mode: "api", URL: openAIBase}, "synthetic"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unexpected discovery result: %v", err)
	}
	select {
	case address := <-dialed:
		if address != "api.openai.com:443" {
			t.Fatalf("provider transport dialed %q", address)
		}
	default:
		t.Fatal("provider transport did not select a destination")
	}
}

func TestResponseOutputBounds(t *testing.T) {
	const textPrefix = `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"`
	const textSuffix = `"}]}]}`
	max := strings.Repeat("é", MaxOutputBytes/2)
	if out, err := readResponse(strings.NewReader(textPrefix + max + textSuffix)); out != max || err != nil {
		t.Fatalf("exact byte limit: output length %d, %v", len(out), err)
	}
	for _, body := range []string{textPrefix + max + "!" + textSuffix, localTurn + strings.Repeat(" ", maxResponseBytes)} {
		if out, err := readResponse(strings.NewReader(body)); out != "" || !errors.Is(err, ErrUncertain) || !errors.Is(err, ErrOutputLimit) {
			t.Fatalf("oversized response: output length %d, %v", len(out), err)
		}
	}
	for _, status := range []string{"incomplete", "failed", ""} {
		body := strings.Replace(localTurn, `"completed"`, `"`+status+`"`, 1)
		if out, err := readResponse(strings.NewReader(body)); out != "" || !errors.Is(err, ErrUncertain) {
			t.Fatalf("nonterminal response %q: %q, %v", status, out, err)
		}
	}
}

func TestStreamRequiresBoundedTerminalCompletion(t *testing.T) {
	const delta = "\ufeff: keepalive\r\nevent: response.output_text.delta\r\ndata: {\"type\":\"response.output_text.delta\",\r\ndata: \"delta\":\"partial\"}\r\n\r\n"
	const terminal = "data: {\"type\":\"response.completed\"}\n\n"
	if out, err := readStream(strings.NewReader(delta + terminal)); out != "partial" || err != nil {
		t.Fatalf("valid stream: %q, %v", out, err)
	}
	for _, ending := range []string{"", strings.TrimSuffix(terminal, "\n"), "data: [DONE]\n\n", "data: {\"type\":\"response.incomplete\"}\n\n"} {
		if out, err := readStream(strings.NewReader(delta + ending)); out != "" || !errors.Is(err, ErrUncertain) {
			t.Fatalf("nonterminal stream %q: %q, %v", ending, out, err)
		}
	}
	if out, err := readStream(strings.NewReader(delta + "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"subscription_sharing_usage_limit_exceeded\",\"message\":\"fixture-private\"}}}\n\n")); out != "" || !errors.Is(err, ErrUncertain) || !errors.Is(err, ErrLimit) || strings.Contains(err.Error(), "fixture-private") {
		t.Fatalf("stream usage limit: %q, %v", out, err)
	}
	oversize, err := json.Marshal(strings.Repeat("é", MaxOutputBytes/2+1))
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		"data: {\"type\":\"response.output_text.delta\",\"delta\":" + string(oversize) + "}\n\n" + terminal,
		"data: " + strings.Repeat("x", maxEventBytes) + "\n\n" + terminal,
		strings.Repeat(":"+strings.Repeat("x", 4094)+"\n", maxResponseBytes/4096) + terminal,
	} {
		if out, err := readStream(strings.NewReader(body)); out != "" || !errors.Is(err, ErrOutputLimit) || !errors.Is(err, ErrUncertain) {
			t.Fatalf("oversized stream: output length %d, %v", len(out), err)
		}
	}
}

func TestCanceledCatalogDoesNotDispatch(t *testing.T) {
	root := testRoot(t)
	writeConfig(t, root, config{Accounts: map[string]grant{
		"lab": {Mode: "local", URL: "http://127.0.0.1:1234/v1", Models: []string{"demo"}},
	}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var cancelCatalog bool
	s := service{transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet {
			t.Fatal("inference was dispatched after cancellation")
		}
		if cancelCatalog {
			cancel()
		}
		return wireResponse(http.StatusOK, localCatalog)
	})}
	list, err := s.list(ctx, root)
	if err != nil || len(list) != 1 || list[0].Status != "ready" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	cancelCatalog = true
	if out, err := s.infer(ctx, root, "lab", "demo", "static", list[0].Binding); out != "" || !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrUncertain) {
		t.Fatalf("canceled before dispatch: %q, %v", out, err)
	}
}

func TestChatGPTLimitDoesNotFallBackToAPIKey(t *testing.T) {
	root := testRoot(t)
	writeConfig(t, root, config{Profile: "connected", Accounts: map[string]grant{
		"api":  {Mode: "api", Key: "fixture-api-key", Models: []string{"demo"}},
		"plan": {Mode: "chatgpt", Models: []string{"demo"}},
	}})
	var useAPI, posts int
	s := service{
		token: func(context.Context, *os.Root, string, func() bool) (string, string, error) {
			return "fixture-session", "opaque-account", nil
		},
		transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.Header.Get("Authorization") {
			case "Bearer fixture-api-key":
				useAPI++
				return wireResponse(http.StatusOK, localCatalog)
			case "Bearer fixture-session":
				if req.Method == http.MethodGet {
					return wireResponse(http.StatusOK, `{"models":[{"slug":"demo","visibility":"list"}]}`)
				}
				posts++
				return wireResponse(http.StatusTooManyRequests, `{"error":{"code":"subscription_sharing_usage_limit_exceeded","message":"fixture-session"}}`)
			default:
				t.Fatal("unexpected credential")
				return nil, nil
			}
		}),
	}
	ctx := context.Background()
	accounts, err := s.list(ctx, root)
	if err != nil || len(accounts) != 2 || accounts[1].Status != "ready" || accounts[1].Account != "plan" {
		t.Fatalf("list = %+v, %v", accounts, err)
	}
	if _, err := s.infer(ctx, root, "plan", "demo", "static", accounts[1].Binding); !errors.Is(err, ErrLimit) || errors.Is(err, ErrUncertain) || strings.Contains(err.Error(), "fixture-session") {
		t.Fatalf("usage denial: %v", err)
	}
	if posts != 1 || useAPI != 1 {
		t.Fatalf("plan POSTs = %d; API activity beyond listing = %d", posts, useAPI-1)
	}
}
