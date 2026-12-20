package builtin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOMTIntelligenceSnapshotRejectsPathSubstitution(t *testing.T) {
	project := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(project, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("approved.go", "package approved")
	write("extra.go", "package private")
	p := omtIntelProfile{Root: project, Files: []string{"approved.go"}}
	snapshot, err := omtIntelSnapshot(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(snapshot) })
	write("approved.go", "package changed")
	got, err := os.ReadFile(filepath.Join(snapshot, "approved.go"))
	if err != nil || string(got) != "package approved" {
		t.Fatalf("reviewed source changed: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(snapshot, "extra.go")); !os.IsNotExist(err) {
		t.Fatalf("unlisted source copied: %v", err)
	}
	for _, link := range []func(string, string) error{os.Symlink, os.Link} {
		target := filepath.Join(project, "substituted.go")
		if err := link(filepath.Join(project, "extra.go"), target); err != nil {
			t.Fatal(err)
		}
		p.Files = []string{"substituted.go"}
		if path, err := omtIntelSnapshot(t.Context(), p); err == nil {
			os.RemoveAll(path)
			t.Fatal("approved path redirected to an unlisted file")
		}
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(project, alias); err != nil {
		t.Fatal(err)
	}
	p.Root, p.Files = alias, []string{"approved.go"}
	if path, err := omtIntelSnapshot(t.Context(), p); err == nil {
		os.RemoveAll(path)
		t.Fatal("project root redirected through a symlink")
	}
}

func TestOMTIntelligenceFrameBounds(t *testing.T) {
	for _, tc := range []struct { name, packet string; budget int }{
		{"duplicate length", "Content-Length: 2\r\nContent-Length: 2\r\n\r\n{}", 100},
		{"truncated", "Content-Length: 3\r\n\r\n{}", 100},
		{"cumulative cap", "Content-Length: 2\r\n\r\n{}", 22},
		{"frame cap", "Content-Length: 8888888\r\n\r\n", 10 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := omtIntelReadFrame(bufio.NewReader(strings.NewReader(tc.packet)), &tc.budget); err == nil {
				t.Fatal("accepted malformed or oversized frame")
			}
		})
	}
}

type omtIntelTestPeer struct {
	read *bufio.Reader
	wire *omtIntelWire
	budget int
}

func omtIntelTestWire(t *testing.T) (*omtIntelWire, *omtIntelTestPeer) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil { t.Fatal(err) }
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	wire := &omtIntelWire{ctx: ctx, stop: cancel, stdin: w, frames: make(chan []byte, 8)}
	t.Cleanup(func() { cancel(); r.Close(); w.Close() })
	context.AfterFunc(ctx, func() { r.Close(); w.Close() })
	return wire, &omtIntelTestPeer{read: bufio.NewReader(r), wire: wire, budget: 1 << 20}
}

func (p *omtIntelTestPeer) take(field, value string) (map[string]json.RawMessage, error) {
	frame, err := omtIntelReadFrame(p.read, &p.budget)
	if err != nil { return nil, err }
	var req map[string]json.RawMessage
	if err := json.Unmarshal(frame, &req); err != nil { return nil, err }
	if field != "" && string(req[field]) != fmt.Sprintf("%q", value) {
		return nil, fmt.Errorf("expected %s=%q, received %s", field, value, frame)
	}
	return req, nil
}

func (p *omtIntelTestPeer) give(format string, args ...any) {
	select {
	case p.wire.frames <- []byte(fmt.Sprintf(format, args...)):
	case <-p.wire.ctx.Done():
	}
}

func TestOMTLSPNavigationLimitsAndReverseRequests(t *testing.T) {
	wire, peer := omtIntelTestWire(t)
	result := make(chan error, 1)
	go func() {
		result <- func() error {
			init, err := peer.take("method", "initialize")
			if err != nil { return err }
			peer.give(`{"jsonrpc":"2.0","id":%s,"result":{"capabilities":{"positionEncoding":"utf-16"}}}`, init["id"])
			if _, err := peer.take("method", "initialized"); err != nil { return err }
			if _, err := peer.take("method", "textDocument/didOpen"); err != nil { return err }
			query, err := peer.take("method", "textDocument/definition")
			if err != nil { return err }
			peer.give(`{"jsonrpc":"2.0","id":"reverse","method":"workspace/applyEdit","params":{}}`)
			refusal, err := peer.take("", "")
			if err != nil { return err }
			if string(refusal["id"]) != `"reverse"` || len(refusal["error"]) == 0 {
				return fmt.Errorf("workspace edit not refused: %v", refusal)
			}
			peer.give(`{"jsonrpc":"2.0","id":%s,"result":[{"targetUri":"file:///workspace/lib%%20file.go","targetSelectionRange":{"start":{"line":4,"character":1}}},{"uri":"file:///workspace/private.go"},{"uri":"file:///workspace/x/../main.go"},{"uri":"file://remote/workspace/main.go"}]}`, query["id"])
			return nil
		}()
	}()
	profile := omtIntelProfile{Language: "go", Files: []string{"main.go", "lib file.go"}}
	page, err := omtLSPInteract(wire.ctx, wire, Page{}, profile, "profile", "main.go", "definition", "x", omtLSPPosition{})
	if err != nil { t.Fatal(err) }
	if err := <-result; err != nil { t.Fatal(err) }
	if len(page.Actions) != 1 || page.Actions[0].Key != "profile|lib file.go|5:2" || !strings.Contains(page.Text, "3 omitted") {
		t.Fatalf("unexpected navigation page: %+v", page)
	}
	if omtLSPPositionIn("a💡", omtLSPPosition{Character: 2}) || !omtLSPPositionIn("a💡", omtLSPPosition{Character: 3}) {
		t.Fatal("UTF-16 positioning accepts a split surrogate pair or rejects its end")
	}
}

func TestOMTLSPPublishedDiagnosticsMatchSelectedFile(t *testing.T) {
	wire, peer := omtIntelTestWire(t)
	result := make(chan error, 1)
	go func() {
		result <- func() error {
			init, err := peer.take("method", "initialize")
			if err != nil { return err }
			peer.give(`{"jsonrpc":"2.0","id":%s,"result":{"capabilities":{}}}`, init["id"])
			if _, err := peer.take("method", "initialized"); err != nil { return err }
			if _, err := peer.take("method", "textDocument/didOpen"); err != nil { return err }
			peer.give(`{"jsonrpc":"2.0","method":"textDocument/publishDiagnostics","params":{"uri":"file:///workspace/other.go","diagnostics":[]}}`)
			peer.give(`{"jsonrpc":"2.0","method":"textDocument/publishDiagnostics","params":{"uri":"file:///workspace/main.go","diagnostics":[{"range":{"start":{"line":2,"character":3}},"severity":2,"message":"not used\u001b"}]}}`)
			return nil
		}()
	}()
	page, err := omtLSPInteract(wire.ctx, wire, Page{}, omtIntelProfile{Language: "go"}, "go", "main.go", "diagnostics", "x", omtLSPPosition{})
	if err != nil { t.Fatal(err) }
	if err := <-result; err != nil { t.Fatal(err) }
	if !strings.Contains(page.Text, "3:4 warning: not used") || strings.ContainsRune(page.Text, '\x1b') || len(page.Actions) != 1 || page.Actions[0].Key != "go|main.go|3:4" {
		t.Fatalf("unexpected diagnostics: %+v", page)
	}
}

func TestOMTDAPConfigurationAndRepeatedControl(t *testing.T) {
	wire, peer := omtIntelTestWire(t)
	session := &omtDebugSession{
		wire: wire, profile: omtIntelProfile{ID: "demo", Program: "bin/demo"}, id: "session", revision: 1,
		gate: make(chan struct{}, 1), initialized: make(chan struct{}), pending: make(map[int]chan omtDebugPacket), thread: -1,
	}
	done := make(chan struct{})
	go func() { session.receive(); close(done) }()
	t.Cleanup(func() { wire.stop(); <-done })
	peerErr := make(chan error, 1)
	go func() {
		peerErr <- func() error {
			init, err := peer.take("command", "initialize")
			if err != nil { return err }
			peer.give(`{"seq":1,"type":"response","request_seq":%s,"command":"initialize","success":true,"body":{"supportsConfigurationDoneRequest":true}}`, init["seq"])
			launch, err := peer.take("command", "launch")
			if err != nil { return err }
			if !strings.Contains(string(launch["arguments"]), `"program":"/workspace/bin/demo"`) {
				return fmt.Errorf("launch omitted approved target: %s", launch["arguments"])
			}
			peer.give(`{"seq":2,"type":"request","command":"runInTerminal","arguments":{"args":["unsafe"]}}`)
			refusal, err := peer.take("command", "runInTerminal")
			if err != nil || string(refusal["success"]) != "false" { return fmt.Errorf("reverse terminal request not rejected: %v", err) }
			peer.give(`{"seq":3,"type":"event","event":"initialized"}`)
			config, err := peer.take("command", "configurationDone")
			if err != nil { return err }
			peer.give(`{"seq":4,"type":"response","request_seq":%s,"command":"configurationDone","success":true}`, config["seq"])
			peer.give(`{"seq":5,"type":"event","event":"stopped","body":{"reason":"entry","threadId":1}}`)
			peer.give(`{"seq":6,"type":"response","request_seq":%s,"command":"launch","success":true}`, launch["seq"])
			next, err := peer.take("command", "next")
			if err != nil { return err }
			peer.give(`{"seq":7,"type":"event","event":"stopped","body":{"reason":"step","threadId":1}}`)
			peer.give(`{"seq":8,"type":"response","request_seq":%s,"command":"next","success":true}`, next["seq"])
			return nil
		}()
	}()
	if err := session.launch(wire.ctx); err != nil { t.Fatal(err) }
	var step Request
	for _, a := range session.page().Actions {
		if a.Op == "next" { step = Request{Op: a.Op, Key: a.Key} }
	}
	if step.Op == "" { t.Fatal("first stop cannot be stepped") }
	page, err := session.action(wire.ctx, step)
	if err != nil || !strings.Contains(page.Text, "Paused: step") { t.Fatalf("lost new stop event: %+v, %v", page, err) }
	if err := <-peerErr; err != nil { t.Fatal(err) }
	replay, err := session.action(wire.ctx, step)
	if err != nil || replay.Text != page.Text { t.Fatalf("duplicate control did not return its recorded outcome: %+v, %v", replay, err) }
	if _, err := session.action(wire.ctx, Request{Op: "continue", Key: step.Key}); err == nil { t.Fatal("accepted a different command against a stale revision") }
}
