package model

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"tuktuk/internal/home"
)

func TestFirstLoginUsesOnlyVisibleModels(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "")
	root := testRoot(t)
	catalog := `{"models":[{"slug":"z","visibility":"list","display_name":"Zed"},{"slug":"hidden","visibility":"hide"},{"slug":"bad name","visibility":"list"},{"slug":"a","visibility":"list"}]}`
	s := service{
		token: func(context.Context, *os.Root, string, func() bool) (string, string, error) {
			return "synthetic-secret", "opaque", nil
		},
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != openAIBase+"/models" || r.Method != "GET" {
				t.Fatal("unexpected provider request")
			}
			return wireResponse(200, catalog)
		}),
	}
	a, err := s.enroll(t.Context(), root, func() bool { return canEnroll(root) })
	if err != nil || !slices.Equal(a.Models, []string{"z", "a"}) || a.Labels["z"] != "Zed" ||
		!a.LocalFind || a.FileSharing["z"] != "ask" || a.FileSharing["a"] != "ask" || !ValidBinding(a.Binding) {
		t.Fatal(a, err)
	}
	data, err := home.ReadPrivateConfig(root, configName)
	if err != nil || strings.Contains(string(data), "synthetic-secret") {
		t.Fatal("unsafe provider config", err)
	}
	catalog = strings.Replace(catalog, "hidden", "new", 1)
	catalog = strings.Replace(catalog, "hide", "list", 1)
	list, err := s.list(t.Context(), root)
	if err != nil || len(list) != 1 || !slices.Equal(list[0].Models, a.Models) || list[0].Binding != a.Binding {
		t.Fatal("new catalog entry expanded existing grant", list, err)
	}
	if err := home.Create(root, configName, []byte(`{}`)); !errors.Is(err, os.ErrExist) {
		t.Fatal("overwrote existing configuration", err)
	}
}

func TestFirstLoginKeepsCustomConfigCreatedDuringCatalogFetch(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root := testRoot(t)
	s := service{
		token: func(context.Context, *os.Root, string, func() bool) (string, string, error) {
			return "test-chatgpt-token", "opaque", nil
		},
		transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			if err := AddCustom(root, firstAccount, "https://example.test/v1", []string{"custom-demo"}, "custom",
				func() (string, error) { return "test-custom-key", nil }); err != nil {
				t.Fatal(err)
			}
			return wireResponse(200, `{"models":[{"slug":"chatgpt-demo","visibility":"list"}]}`)
		}),
	}
	if _, err := s.enroll(t.Context(), root, func() bool { return canEnroll(root) }); !errors.Is(err, ErrConfig) {
		t.Fatal("first-use sign-in published over an existing configuration", err)
	}
	c, err := load(root)
	if err != nil {
		t.Fatal(err)
	}
	g := c.Accounts[firstAccount]
	if g.Mode != "custom" || !slices.Equal(g.Models, []string{"custom-demo"}) {
		t.Fatal("first-use sign-in replaced the custom grant")
	}
}

func TestLoginCannotEnableManagedCloudAccess(t *testing.T) {
	root := testRoot(t)
	for _, profile := range []string{"restricted", "air-gapped", "connected"} {
		t.Setenv("TUKTUK_PROFILE", profile)
		if profile == "connected" {
			writeConfig(t, root, config{Profile: "local", Accounts: map[string]grant{"personal": {Mode: "chatgpt", Models: []string{"demo"}}}})
		}
		opts, err := SignInOptions(root)
		if err != nil || opts.Setup || len(opts.Accounts) != 0 {
			t.Fatalf("%s: %+v %v", profile, opts, err)
		}
		_, err = Connect(t.Context(), root, "personal", true, func(string) error { t.Fatal("unexpected OAuth prompt"); return nil })
		if !errors.Is(err, ErrDisabled) {
			t.Fatal(profile, err)
		}
	}
}
