package main

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"tuktuk/internal/builtin"
	"tuktuk/internal/plan"
)

const builtinPluginsPath = "plugins/builtins"

func (c client) plugin(args []string) error {
	if len(args) == 1 && args[0] == "list" {
		data, err := c.call(http.MethodGet, builtinPluginsPath, nil)
		if err != nil {
			return err
		}
		_, err = fmt.Printf("%s\n", data)
		return err
	}
	if len(args) != 2 {
		return errors.New(usage)
	}
	action, name := args[0], args[1]
	switch action {
	case "install", "update", "remove":
		name := distributionName(name)
		if name == "" {
			return errors.New(usage)
		}
		return c.post(builtinPluginsPath+"/distribution", struct {
			Name   string `json:"name"`
			Action string `json:"action"`
		}{Name: name, Action: action})
	case "enable":
		// Bare IDs still enable imported cards. An explicit card/ prefix also
		// reaches cards whose IDs overlap the built-in omt- namespace.
		if id, card := strings.CutPrefix(name, "card/"); card || !strings.HasPrefix(name, "omt-") {
			if !plan.ValidID(id) {
				return errors.New(usage)
			}
			return c.post("plugins/"+id+"/enable", struct{}{})
		}
		fallthrough
	case "disable":
		if id := builtinPluginID(name); id != "" {
			return c.setBuiltinEnabled(id, action == "enable")
		}
	}
	return errors.New(usage)
}

func distributionName(name string) string {
	const ohMyTuktuk = "oh-my-tuktuk"
	if name == ohMyTuktuk {
		return name
	}
	if preset, ok := strings.CutPrefix(name, ohMyTuktuk+"/"); ok && plan.ValidID(preset) {
		return name
	}
	if id := builtinPluginID(name); id != "" {
		return "omt-" + strings.TrimPrefix(id, "omt-")
	}
	return ""
}

func builtinPluginID(name string) string {
	alias, prefixed := strings.CutPrefix(name, "omt-")
	switch alias {
	case "usage", "git", "files", "agents", "memory", "mcp":
		return alias
	}
	if prefixed && alias != "" && plan.ValidID(name) {
		return name
	}
	return ""
}

func (c client) setBuiltinEnabled(id string, enabled bool) error {
	data, err := c.call(http.MethodGet, builtinPluginsPath, nil)
	if err != nil {
		return err
	}
	var items []builtin.Info
	if err := json.Unmarshal(data, &items); err != nil {
		return err
	}
	for _, item := range items {
		if item.ID != id {
			continue
		}
		if !item.Installed {
			return fmt.Errorf("built-in plugin %q is not installed; run tuktuk plugin install %s first", id, id)
		}
		return c.post(builtinPluginsPath+"/"+id+"/permission", struct {
			Permission string `json:"permission"`
			Enabled    bool   `json:"enabled"`
		}{Permission: item.Permission, Enabled: enabled})
	}
	return fmt.Errorf("unknown built-in plugin %q", id)
}
