package main

import (
	"encoding/json/v2"
	"net/http"
	"strings"
	"testing"

	"tuktuk/internal/builtin"
	"tuktuk/internal/extensions"
	"tuktuk/internal/home"
)

func TestPluginCLIBundleLifecycle(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	c := startCLI(t, root)
	run := func(args ...string) {
		t.Helper()
		if err := clientCommand(root, append([]string{"plugin"}, args...)); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}

	if err := clientCommand(root, []string{"plugin", "enable", "omt-workspace"}); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("enable before installation: %v", err)
	}
	run("install", "oh-my-tuktuk/minimal")
	checkBuiltinCLIState(t, c, "omt-workspace", true, false)
	checkBuiltinCLIState(t, c, "omt-sessions", true, false)
	checkBuiltinCLIState(t, c, "omt-marketplace", false, false)

	run("enable", "omt-workspace")
	run("update", "oh-my-tuktuk/minimal")
	checkBuiltinCLIState(t, c, "omt-workspace", true, true)
	checkBuiltinCLIState(t, c, "omt-sessions", true, false)

	run("disable", "omt-workspace")
	checkBuiltinCLIState(t, c, "omt-workspace", true, false)
	run("remove", "oh-my-tuktuk/minimal")
	checkBuiltinCLIState(t, c, "omt-workspace", false, false)
}

func TestPluginCLICardAndBuiltinAliasStaySeparate(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	for _, id := range []string{"agents", "omt-agents"} {
		dir := "imports/" + id
		if err := root.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		manifest := `{"version":1,"id":"` + id + `","permissions":["ui:inspector"]}`
		if err := home.Atomic(root, dir+"/manifest.json", []byte(manifest)); err != nil {
			t.Fatal(err)
		}
		const ui = `{"slot":"app.inspector","title":"Agent checklist","text":"Review pending work."}`
		if err := home.Atomic(root, dir+"/ui.json", []byte(ui)); err != nil {
			t.Fatal(err)
		}
	}
	c := startCLI(t, root)
	for _, args := range [][]string{
		{"enable", "agents"},
		{"enable", "card/omt-agents"},
	} {
		if err := clientCommand(root, append([]string{"plugin"}, args...)); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	checkBuiltinCLIState(t, c, "agents", true, false)
	for _, command := range []struct {
		action, name       string
		installed, enabled bool
	}{
		{action: "enable", name: "omt-agents", installed: true, enabled: true},
		{action: "disable", name: "agents", installed: true},
		{action: "remove", name: "agents"},
		{action: "install", name: "omt-agents", installed: true},
	} {
		if err := clientCommand(root, []string{"plugin", command.action, command.name}); err != nil {
			t.Fatalf("%s %s: %v", command.action, command.name, err)
		}
		checkBuiltinCLIState(t, c, "agents", command.installed, command.enabled)
	}

	for _, id := range []string{"agents", "omt-agents"} {
		data, err := c.call(http.MethodGet, "plugins/"+id+"/preview", nil)
		if err != nil {
			t.Fatal(err)
		}
		var card extensions.Preview
		if err := json.Unmarshal(data, &card); err != nil {
			t.Fatal(err)
		}
		if card.State != "enabled" {
			t.Fatalf("card %s state: %s", id, card.State)
		}
	}
}

func checkBuiltinCLIState(t *testing.T, c client, id string, installed, enabled bool) {
	t.Helper()
	data, err := c.call(http.MethodGet, builtinPluginsPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	var items []builtin.Info
	if err := json.Unmarshal(data, &items); err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.ID != id {
			continue
		}
		if item.Installed != installed || item.Enabled != enabled {
			t.Fatalf("%s: installed=%t enabled=%t, want %t %t", id, item.Installed, item.Enabled, installed, enabled)
		}
		return
	}
	t.Fatalf("%s missing from catalog", id)
}
