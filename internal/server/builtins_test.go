package server

import (
	"context"
	"encoding/json/v2"
	"net/http/httptest"
	"strings"
	"testing"

	"tuktuk/internal/builtin"
	"tuktuk/internal/home"
)

func TestBuiltinPermissionSurvivesRestart(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := home.Atomic(root, "memory-scopes.json", []byte(`{"privateexample":"read"}`)); err != nil {
		t.Fatal(err)
	}
	for pass := range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		secret := home.Token(32)
		h, e, err := newHandler(ctx, root, host, secret)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		call := func(path, body string, want int) string {
			t.Helper()
			method := "GET"
			if body != "" {
				method = "POST"
			}
			r := httptest.NewRequest(method, origin+builtinPath+path, strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+secret)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s: HTTP %d, want %d: %s", path, w.Code, want, w.Body)
			}
			return w.Body.String()
		}
		var tools []builtin.Info
		if err := json.Unmarshal([]byte(call("", "", 200)), &tools); err != nil {
			t.Fatalf("cannot read catalog: %v", err)
		}
		const open = `{"op":"open"}`
		if pass == 0 {
			for _, tool := range tools {
				call("/"+tool.ID+"/run", open, 403)
			}
			call("/distribution", `{"name":"oh-my-tuktuk/developer","action":"install"}`, 200)
			call("/omt-terminal/run", open, 403)
			call("/distribution", `{"name":"oh-my-tuktuk/unknown","action":"install"}`, 400)
			call("/memory/permission", `{"permission":"agents:read","enabled":true}`, 400)
			call("/memory/run", open, 403)
			call("/memory/permission", `{"permission":"memory:scoped","enabled":true}`, 200)
		}
		if !strings.Contains(call("/memory/run", open, 200), "privateexample") {
			t.Fatal("missing approved scope")
		}
		call("/memory/run", `{"op":"open","input":"`+secret+`"}`, 400)
		call("/agents/run", open, 403)
		if pass == 1 {
			call("/memory/permission", `{"permission":"memory:scoped","enabled":false}`, 200)
			call("/memory/run", `{"op":"list","key":"privateexample"}`, 403)
		}
		cancel()
		e.Stop()
		e.Wait()
		<-h.watchDone
	}
	log, err := root.ReadFile("audit.jsonl")
	if err != nil || strings.Contains(string(log), "privateexample") || !strings.Contains(string(log), "plugin.memory.run") {
		t.Fatal("audit must record the operation without disclosing scope data", err)
	}
}
