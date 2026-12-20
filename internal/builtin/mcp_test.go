package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const testMCPToken = "private-bearer-token-012345"

type testMCPServer struct {
	url        string
	calls      atomic.Int32
	inits      atomic.Int32
	deleted    atomic.Int32
	failCall   atomic.Bool
	ready      sync.Map
	initialize func()
	arguments  chan json.RawMessage
}

func localMCP(t *testing.T, onInitialize func()) *testMCPServer {
	t.Helper()
	server := &testMCPServer{arguments: make(chan json.RawMessage, 8), initialize: onInitialize}
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || r.Header.Get("Authorization") != "Bearer "+testMCPToken {
			t.Errorf("request did not use the configured MCP route and authorization")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodDelete {
			if r.Header.Get("MCP-Session-Id") == "" || r.Header.Get("MCP-Protocol-Version") != "2025-06-18" {
				t.Error("session termination omitted the negotiated headers")
			}
			server.ready.Delete(r.Header.Get("MCP-Session-Id"))
			server.deleted.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost || r.Header.Get("Accept") != "application/json, text/event-stream" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("incorrect Streamable HTTP request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var request struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      *int            `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.JSONRPC != "2.0" {
			t.Errorf("invalid JSON-RPC request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if request.Method == "initialize" {
			if r.Header.Get("MCP-Session-Id") != "" || request.ID == nil || !strings.Contains(string(request.Params), `"protocolVersion":"2025-11-25"`) {
				t.Error("invalid MCP initialization")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if server.initialize != nil {
				server.initialize()
			}
			w.Header().Set("MCP-Session-Id", fmt.Sprintf("local-test-session-%d", server.inits.Add(1)))
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"local","version":"1"}}}`, *request.ID)
			return
		}
		if !strings.HasPrefix(r.Header.Get("MCP-Session-Id"), "local-test-session-") || r.Header.Get("MCP-Protocol-Version") != "2025-06-18" {
			t.Error("request did not preserve the negotiated session and protocol version")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if request.Method == "notifications/initialized" {
			if request.ID != nil || request.Params != nil {
				t.Error("initialized notification should have neither an ID nor params")
			}
			server.ready.Store(r.Header.Get("MCP-Session-Id"), true)
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if _, ready := server.ready.Load(r.Header.Get("MCP-Session-Id")); !ready || request.ID == nil {
			t.Error("JSON-RPC request preceded notifications/initialized or has no ID")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch request.Method {
		case "tools/list":
			if string(request.Params) == `{}` {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"tools":[{"name":"not-approved","inputSchema":{"type":"object"}}],"nextCursor":"page-2"}}`, *request.ID)
				return
			}
			if string(request.Params) != `{"cursor":"page-2"}` {
				t.Error("wrong tools/list next cursor")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "\xef\xbb\xbf:comment\r\nid: next\r\ndata:\r\n\r\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\n"+
				"data: {\"jsonrpc\":\"2.0\",\rdata: \"id\":%d,\"result\":{\"tools\":[{\"name\":\"echo\",\"description\":\"Echo the input\",\"inputSchema\":{\"type\":\"object\",\"properties\":{\"message\":{\"type\":\"string\"}}}}]}}\r\r", *request.ID)
		case "tools/call":
			var params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if json.Unmarshal(request.Params, &params) != nil || params.Name != "echo" || len(params.Arguments) == 0 {
				t.Error("tool call did not use its reviewed name and arguments")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			server.calls.Add(1)
			server.arguments <- params.Arguments
			if server.failCall.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":"echo OK, credential %s"}]}}`, *request.ID, testMCPToken)
		default:
			t.Errorf("unexpected MCP request method %q", request.Method)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	server.url = httpServer.URL + "/mcp"
	t.Cleanup(httpServer.Close)
	return server
}

func mcpTestHost(t *testing.T) Host {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mcpPlugin.SetEnabled(Host{Root: root}, false); root.Close() })
	return Host{Root: root}
}

func writeMCPTestConfig(t *testing.T, host Host, endpoint string, tools ...string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"servers": map[string]mcpServer{"local": {URL: endpoint, Token: testMCPToken, Tools: tools}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Root.WriteFile("mcp.json", data, 0600); err != nil {
		t.Fatal(err)
	}
}

func mcpTestPage(t *testing.T, host Host, req Request) Page {
	t.Helper()
	page, err := mcpPlugin.Open(context.Background(), host, req)
	if err != nil {
		t.Fatalf("%s: %v", req.Op, err)
	}
	return page
}

func mcpTestAction(t *testing.T, page Page, op, input string) Request {
	t.Helper()
	if len(page.Actions) != 1 || page.Actions[0].Op != op {
		t.Fatalf("expected one %s action: %+v", op, page.Actions)
	}
	return Request{Op: op, Key: page.Actions[0].Key, Input: input}
}

func mcpTestPrepare(t *testing.T, host Host) Request {
	t.Helper()
	open := mcpTestPage(t, host, Request{Op: "open"})
	browse := mcpTestPage(t, host, mcpTestAction(t, open, "browse", ""))
	if strings.Contains(browse.Text, "not-approved") {
		t.Fatal("discovery disclosed an unapproved tool")
	}
	inspect := mcpTestAction(t, browse, "inspect", "")
	forged := inspect
	forged.Key = strings.Replace(forged.Key, ":echo:", ":not-approved:", 1)
	if _, err := mcpPlugin.Open(context.Background(), host, forged); err == nil {
		t.Fatal("forged discovery action selected an unapproved tool")
	}
	detail := mcpTestPage(t, host, inspect)
	if !strings.Contains(detail.Text, `"message":{"type":"string"}`) || !strings.Contains(detail.Text, "Echo the input") {
		t.Fatalf("missing tool description or argument schema: %s", detail.Text)
	}
	return mcpTestAction(t, detail, "review", "")
}

func TestMCPStreamableHTTPReviewAndCall(t *testing.T) {
	host := mcpTestHost(t)
	server := localMCP(t, nil)
	writeMCPTestConfig(t, host, server.url, "echo")
	review := mcpTestPrepare(t, host)
	for _, args := range []string{`["hello"]`, `{"x":1,"\u0078":2}`, `{} {}`, `{"x":1,}`, `{"x":[1,]}`} {
		review.Input = args
		if _, err := mcpPlugin.Open(context.Background(), host, review); err == nil {
			t.Fatalf("accepted ambiguous or invalid review input %q", args)
		}
	}
	review.Input = "{\n  \"message\": \"Hello\", \"nil\": null\n}"
	page := mcpTestPage(t, host, review)
	call := mcpTestAction(t, page, "call", "")
	if !strings.Contains(page.Text, review.Input) || !strings.Contains(page.Text, server.url) || page.Actions[0].Confirm == "" || server.calls.Load() != 0 {
		t.Fatal("review did not expose the exact arguments and destination before an explicit confirmation")
	}
	other := mcpTestHost(t)
	writeMCPTestConfig(t, other, server.url, "echo")
	if _, err := mcpPlugin.Open(context.Background(), other, call); err == nil {
		t.Fatal("another host could use a pending review")
	}
	result := mcpTestPage(t, host, call)
	if !strings.Contains(result.Text, "echo OK") || strings.Contains(result.Text, testMCPToken) {
		t.Fatal("tool outcome was not shown or disclosed the configured token")
	}
	select {
	case got := <-server.arguments:
		if string(got) != `{"message":"Hello","nil":null}` {
			t.Fatalf("server received different args: %s", got)
		}
	default:
		t.Fatal("MCP server received no effect")
	}
	if _, err := mcpPlugin.Open(context.Background(), host, call); err == nil || server.calls.Load() != 1 {
		t.Fatal("replay repeated the MCP tool call")
	}
	if server.deleted.Load() != 3 {
		t.Fatal("MCP browse, inspect and tool call did not close their sessions")
	}
}

func TestMCPConfigChangesAndFailedCalls(t *testing.T) {
	host := mcpTestHost(t)
	var reconfigure atomic.Bool
	var endpoint string
	server := localMCP(t, func() {
		if reconfigure.Swap(false) {
			data := fmt.Sprintf(`{"servers":{"local":{"url":%q,"token":%q,"tools":["other"]}}}`, endpoint, testMCPToken)
			if err := host.Root.WriteFile("mcp.json", []byte(data), 0600); err != nil {
				t.Error(err)
			}
		}
	})
	endpoint = server.url
	writeMCPTestConfig(t, host, server.url, "echo")
	review := mcpTestPrepare(t, host)
	review.Input = `{}`
	call := mcpTestAction(t, mcpTestPage(t, host, review), "call", "")
	writeMCPTestConfig(t, host, server.url+"?new-destination=1", "echo")
	if _, err := mcpPlugin.Open(context.Background(), host, call); err == nil || server.inits.Load() != 2 {
		t.Fatal("changing endpoint after review permitted an outbound attempt")
	}
	writeMCPTestConfig(t, host, server.url, "echo")
	call = mcpTestAction(t, mcpTestPage(t, host, review), "call", "")
	reconfigure.Store(true)
	if _, err := mcpPlugin.Open(context.Background(), host, call); err == nil || server.calls.Load() != 0 {
		t.Fatal("revoking the tool during initialization did not prevent the call")
	}
	writeMCPTestConfig(t, host, server.url, "echo")
	call = mcpTestAction(t, mcpTestPage(t, host, review), "call", "")
	server.failCall.Store(true)
	if _, err := mcpPlugin.Open(context.Background(), host, call); err == nil || !strings.Contains(err.Error(), "may have run") {
		t.Fatalf("failed tool call did not report its uncertain outcome: %v", err)
	}
	if _, err := mcpPlugin.Open(context.Background(), host, call); err == nil || server.calls.Load() != 1 {
		t.Fatal("MCP replay retried an effect with a failed response")
	}
}

func TestMCPRejectsUnsafeConfigAndRedirects(t *testing.T) {
	host := mcpTestHost(t)
	if setup := mcpTestPage(t, host, Request{Op: "open"}); !strings.Contains(setup.Text, "mcp.json") || len(setup.Actions) != 0 {
		t.Fatal("empty configuration did not give setup guidance")
	}
	for _, config := range []string{`null`, `{"servers":null}`, `{"servers":{},"servers":{}}`} {
		if err := host.Root.WriteFile("mcp.json", []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := mcpPlugin.Open(context.Background(), host, Request{Op: "open"}); err == nil {
			t.Fatalf("accepted malformed MCP config %q", config)
		}
	}
	for _, endpoint := range []string{"http://localhost/mcp", "http://192.168.0.1/mcp", "https://user:secret@example.org/mcp", "http://127.0.0.1/mcp#fragment"} {
		writeMCPTestConfig(t, host, endpoint, "echo")
		if _, err := mcpPlugin.Open(context.Background(), host, Request{Op: "open"}); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("unsafe MCP endpoint accepted or leaked credentials: %v", err)
		}
	}
	var followed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Add(1) }))
	t.Cleanup(target.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	writeMCPTestConfig(t, host, redirect.URL, "echo")
	open := mcpTestPage(t, host, Request{Op: "open"})
	browse := mcpTestAction(t, open, "browse", "")
	if _, err := mcpPlugin.Open(context.Background(), host, browse); err == nil || followed.Load() != 0 {
		t.Fatal("MCP request followed an endpoint redirect")
	}
	path := filepath.Join(host.Root.Name(), "mcp.json")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := mcpPlugin.Open(context.Background(), host, Request{Op: "open"}); err == nil {
		t.Fatal("MCP accepted a publicly readable configuration")
	}
}

func TestMCPBoundsStreamableHTTPResponse(t *testing.T) {
	host := mcpTestHost(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, strings.Repeat(": ignored\n", mcpWireLimit/10+1))
	}))
	t.Cleanup(server.Close)
	writeMCPTestConfig(t, host, server.URL, "echo")
	open := mcpTestPage(t, host, Request{Op: "open"})
	_, err := mcpPlugin.Open(context.Background(), host, mcpTestAction(t, open, "browse", ""))
	if err == nil || !strings.Contains(err.Error(), "256 KiB limit") {
		t.Fatalf("overlong SSE did not fail with the response bound: %v", err)
	}
}
