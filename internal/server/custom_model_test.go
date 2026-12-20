package server

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/home"
	"tuktuk/internal/model"
)

const (
	customOperator = "custom-operator-sentinel"
	customKey      = "custom-provider-key-sentinel"
	customPath     = "/api/v1/models/custom"
	customBody     = `{"account":"gateway","mode":"custom","url":"https://example.test/v1","models":["org/demo:latest"],"key":"` + customKey + `"}`
)

func customModelServer(t *testing.T, profile string) (http.Handler, *os.Root) {
	t.Helper()
	t.Setenv("TUKTUK_PROFILE", profile)
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	h, e, err := newHandler(t.Context(), root, host, customOperator)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		e.Stop()
		e.Wait()
		if h.watchDone != nil {
			<-h.watchDone
		}
	})
	return h, root
}

func customModelRequest(path, body, bearer, from string, cookie *http.Cookie) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Host = host
	r.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	if from != "" {
		r.Header.Set("Origin", from)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	return r
}

func checkCustomModelResponse(t *testing.T, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("custom account status %d, want %d", w.Code, want)
	}
	if w.Body.Len() != 0 && (want == http.StatusNoContent ||
		strings.Contains(w.Body.String(), customKey) || strings.Contains(w.Body.String(), customOperator)) {
		t.Fatal("custom account returned unexpected data")
	}
	if w.Header().Get("Location") != "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("custom account response redirects or is cacheable")
	}
}

func TestCustomModelAuth(t *testing.T) {
	h, root := customModelServer(t, "connected")
	login := httptest.NewRecorder()
	h.ServeHTTP(login, customModelRequest("/api/v1/login", `{"code":"`+customOperator+`"}`, "", origin, nil))
	if login.Code != http.StatusNoContent || len(login.Result().Cookies()) != 1 {
		t.Fatal("could not create browser session")
	}
	cookie := login.Result().Cookies()[0]
	for _, path := range []string{customPath, "/api/models/custom"} {
		for _, tc := range []struct {
			name, bearer, from string
			cookie             *http.Cookie
			want               int
		}{
			{"anonymous", "", origin, nil, 401},
			{"wrong bearer", "wrong", origin, nil, 401},
			{"cookie only", "", origin, cookie, 403},
			{"wrong bearer with cookie", "wrong", origin, cookie, 403},
			{"cookie without origin", "", "", cookie, 403},
			{"cross-origin bearer", customOperator, "http://127.0.0.1:9999", cookie, 403},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, customModelRequest(path, customBody, tc.bearer, tc.from, tc.cookie))
				checkCustomModelResponse(t, w, tc.want)
			})
		}
	}
	if _, err := root.Lstat("models.json"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("unauthorized request created model configuration", err)
	}
}

func TestCustomModelRegistration(t *testing.T) {
	h, root := customModelServer(t, "")
	const existing = `{"profile":"connected","accounts":{"old":{"mode":"custom","url":"https://old.example/v1","key":"old-key-sentinel","models":["old/model"]}},"governance":{"rules":{"sensitive":"governance-sentinel"},"models":{"old":{"url":"https://old.example/v1","models":{"old/model":{"sensitive":"deny"}}}}}}`
	if err := home.Atomic(root, "models.json", []byte(existing)); err != nil {
		t.Fatal(err)
	}
	var outbound atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		outbound.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(provider.Close)

	call := func(path, body string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, customModelRequest(path, body, customOperator, origin, nil))
		checkCustomModelResponse(t, w, want)
		if want != 204 && w.Body.String() != http.StatusText(want)+"\n" {
			t.Fatal("error disclosed non-status data")
		}
	}
	for _, tc := range []struct{ name, body string }{
		{"syntax", customBody[:len(customBody)-1]},
		{"trailing value", customBody + ` {}`},
		{"unknown field", customBody[:len(customBody)-1] + `,"profile":"connected"}`},
		{"duplicate key field", customBody[:len(customBody)-1] + `,"key":"duplicate"}`},
		{"missing key", strings.Replace(customBody, `,"key":"`+customKey+`"`, "", 1)},
		{"null key", strings.Replace(customBody, `"`+customKey+`"`, "null", 1)},
		{"invalid account", strings.Replace(customBody, `"gateway"`, `"an account"`, 1)},
		{"invalid mode", strings.Replace(customBody, `"custom"`, `"api"`, 1)},
		{"invalid URL", strings.Replace(customBody, "/v1", "/v1?key="+customKey, 1)},
		{"missing models", strings.Replace(customBody, `["org/demo:latest"]`, `[]`, 1)},
		{"wrong model list type", strings.Replace(customBody, `["org/demo:latest"]`, `"demo"`, 1)},
		{"invalid model ID", strings.Replace(customBody, `"org/demo:latest"`, `"invalid model"`, 1)},
		{"duplicate model ID", strings.Replace(customBody, `"org/demo:latest"`, `"same","same"`, 1)},
		{"invalid key", strings.Replace(customBody, customKey, customKey+`\n`, 1)},
		{"operator code as key", strings.Replace(customBody, customKey, customOperator, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) { call(customPath, tc.body, 400) })
	}
	call(customPath, customBody+strings.Repeat(" ", 64<<10), 413)
	if got := contractFile(t, root, "models.json"); string(got) != existing {
		t.Fatal("invalid request changed models.json")
	}

	for i, mode := range []string{"custom", "custom-responses", "anthropic"} {
		path := customPath
		if i == 0 {
			path = "/api/models/custom"
		}
		body := fmt.Sprintf(`{"account":"%s","mode":"%s","url":%q,"models":["org/demo:latest"],"key":%q}`, mode, mode, provider.URL+"/v1/", customKey)
		call(path, body, 204)
	}
	beforeDuplicate := contractFile(t, root, "models.json")
	call(customPath, strings.Replace(customBody, `"gateway"`, `"old"`, 1), 409)
	if !bytes.Equal(beforeDuplicate, contractFile(t, root, "models.json")) {
		t.Fatal("duplicate request changed models.json")
	}
	info, err := root.Stat("models.json")
	if err != nil || info.Mode() != 0600 {
		t.Fatal("model configuration is not private", err)
	}
	var before, after struct {
		Profile    string                    `json:"profile"`
		Accounts   map[string]map[string]any `json:"accounts"`
		Governance map[string]any            `json:"governance"`
	}
	if json.Unmarshal([]byte(existing), &before) != nil || json.Unmarshal(beforeDuplicate, &after) != nil ||
		after.Profile != "connected" || !reflect.DeepEqual(before.Governance, after.Governance) ||
		!reflect.DeepEqual(before.Accounts["old"], after.Accounts["old"]) {
		t.Fatal("existing grant or governance policy changed")
	}
	for _, mode := range []string{"custom", "custom-responses", "anthropic"} {
		g := after.Accounts[mode]
		if g["key"] != customKey || g["url"] != provider.URL+"/v1" || g["mode"] != mode ||
			!reflect.DeepEqual(g["models"], []any{"org/demo:latest"}) {
			t.Fatal("provider grant differs from the submitted configuration", mode)
		}
	}

	catalog := httptest.NewRequest(http.MethodGet, "/api/v1/models", nil)
	catalog.Host = host
	catalog.Header.Set("Authorization", "Bearer "+customOperator)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, catalog)
	checkCustomModelResponse(t, w, 200)
	var accounts []model.Account
	if json.Unmarshal(w.Body.Bytes(), &accounts) != nil || len(accounts) != 4 || outbound.Load() != 0 || strings.Contains(w.Body.String(), "old-key-sentinel") {
		t.Fatal("catalog is missing accounts, contacted a provider, or exposed a key")
	}
	audit := contractFile(t, root, "audit.jsonl")
	var customEvents []int
	for line := range bytes.SplitSeq(audit, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var event struct {
			Action string `json:"action"`
			Status int    `json:"status"`
		}
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal("invalid audit event")
		}
		if event.Action == "model.custom" {
			customEvents = append(customEvents, event.Status)
		}
	}
	if n := len(customEvents); n < 4 || !reflect.DeepEqual(customEvents[n-4:], []int{0, 204, 0, 409}) {
		t.Fatal("custom account success and denial were not audited")
	}
	for _, private := range []string{customKey, customOperator, "old-key-sentinel", provider.URL, "org/demo:latest"} {
		if bytes.Contains(audit, []byte(private)) {
			t.Fatal("audit exposed request or configuration data")
		}
	}
}

func TestCustomModelConfigCeilings(t *testing.T) {
	for _, tc := range []struct {
		name, profile, config string
		mode                  fs.FileMode
		want                  int
	}{
		{"restricted", "restricted", "", 0, 403},
		{"air-gapped", "air-gapped", "", 0, 403},
		{"local", "connected", `{"profile":"local","accounts":{}}`, 0600, 403},
		{"implicit local", "connected", `{"accounts":{}}`, 0600, 403},
		{"invalid", "connected", `{"profile":"invalid-config-sentinel"}`, 0600, 409},
		{"immutable", "connected", `{"profile":"connected","accounts":{}}`, 0400, 409},
		{"not private", "connected", `{"profile":"connected","accounts":{}}`, 0644, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, root := customModelServer(t, tc.profile)
			if tc.config != "" {
				if err := root.WriteFile("models.json", []byte(tc.config), tc.mode); err != nil {
					t.Fatal(err)
				}
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, customModelRequest(customPath, customBody, customOperator, "", nil))
			checkCustomModelResponse(t, w, tc.want)
			if w.Body.String() != http.StatusText(tc.want)+"\n" {
				t.Fatal("configuration error disclosed non-status data")
			}
			got, err := root.ReadFile("models.json")
			if tc.config == "" {
				if !errors.Is(err, fs.ErrNotExist) {
					t.Fatal("prohibited request created models.json", err)
				}
			} else if err != nil || string(got) != tc.config {
				t.Fatal("prohibited request changed models.json", err)
			}
		})
	}
}

func TestCustomModelConcurrentRegistration(t *testing.T) {
	h, root := customModelServer(t, "connected")
	const requests = 12
	type result struct {
		account, key string
		response     *httptest.ResponseRecorder
	}
	start := make(chan struct{})
	results := make(chan result, requests)
	for i := range requests {
		go func() {
			account := fmt.Sprintf("provider-%d", i)
			if i < 4 {
				account = "shared"
			}
			key := fmt.Sprintf("key-%d", i)
			body := strings.Replace(strings.Replace(customBody, "gateway", account, 1), customKey, key, 1)
			path := customPath
			if i%2 == 0 {
				path = "/api/models/custom"
			}
			w := httptest.NewRecorder()
			<-start
			h.ServeHTTP(w, customModelRequest(path, body, customOperator, "", nil))
			results <- result{account, key, w}
		}()
	}
	close(start)
	winners := make(map[string]string)
	for range requests {
		r := <-results
		if r.account == "shared" && r.response.Code == 409 {
			checkCustomModelResponse(t, r.response, 409)
			continue
		}
		checkCustomModelResponse(t, r.response, 204)
		if _, duplicate := winners[r.account]; duplicate {
			t.Fatal("more than one request registered the same account")
		}
		winners[r.account] = r.key
	}
	var cfg struct {
		Profile  string `json:"profile"`
		Accounts map[string]struct {
			Key string `json:"key"`
		} `json:"accounts"`
	}
	if len(winners) != requests-3 || json.Unmarshal(contractFile(t, root, "models.json"), &cfg) != nil ||
		cfg.Profile != "connected" || len(cfg.Accounts) != len(winners) {
		t.Fatal("concurrent registration lost or duplicated accounts")
	}
	for name, key := range winners {
		if cfg.Accounts[name].Key != key {
			t.Fatal("concurrent registration overwrote the winning credential", name)
		}
	}
}

func TestCustomModelConfigSizeLimit(t *testing.T) {
	h, root := customModelServer(t, "connected")
	const keySize = 16 << 10
	key := strings.Repeat("x", keySize)
	var before []byte
	for i := range 4 {
		body := strings.Replace(strings.Replace(customBody, "gateway", fmt.Sprintf("provider-%d", i), 1), customKey, key, 1)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, customModelRequest(customPath, body, customOperator, "", nil))
		after := contractFile(t, root, "models.json")
		if i == 3 {
			checkCustomModelResponse(t, w, 413)
			if !bytes.Equal(before, after) || w.Body.String() != http.StatusText(413)+"\n" {
				t.Fatal("oversized update rewrote the configuration or disclosed private data")
			}
		} else {
			checkCustomModelResponse(t, w, 204)
			before = after
		}
	}
}
