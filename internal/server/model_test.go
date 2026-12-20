package server

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/home"
	"tuktuk/internal/model"
)

func TestModelRoutesRequireOperatorAndExplicitDiscovery(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var discoveries atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		discoveries.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"demo"}]}`)
	}))
	defer provider.Close()
	config := fmt.Sprintf(`{"profile":"local","accounts":{"lab":{"mode":"local","url":%q,"models":["demo"]},"remote":{"mode":"chatgpt","models":["demo"]}}}`, provider.URL+"/v1")
	if err := home.Atomic(root, "models.json", []byte(config)); err != nil {
		t.Fatal(err)
	}
	secret := home.Token(32)
	handler, _, err := newHandler(t.Context(), root, host, secret)
	if err != nil {
		t.Fatal(err)
	}
	var session *http.Cookie
	call := func(code int, method, path, body, from string, bearer bool, discovery ...string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+"/api/"+path, strings.NewReader(body))
		if from != "" {
			r.Header.Set("Origin", from)
		}
		for _, value := range discovery {
			r.Header.Add("X-TukTuk-Discovery", value)
		}
		if bearer {
			r.Header.Set("Authorization", "Bearer "+secret)
		} else if session != nil {
			r.AddCookie(session)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %s: got %d %s; want %d", method, path, w.Code, w.Body, code)
		}
		return w
	}
	account := `{"account":"lab"}`
	command := `{"taskId":"task","seq":2,"binding":"` + strings.Repeat("a", 64) + `","commandId":"inspect"}`
	call(401, "GET", "models", "", "", false)
	call(401, "POST", "models/login", account, origin, false)
	call(401, "POST", "models/logout", account, origin, false)
	call(401, "POST", "runs/missing/model", command, origin, false)
	login := call(204, "POST", "login", `{"code":"`+secret+`"}`, origin, false)
	session = login.Result().Cookies()[0]
	call(200, "GET", "runs", "", "", false)
	call(403, "GET", "models", "", "https://example.test", false, "1")
	call(403, "GET", "models", "", "", false) // An Origin-less same-site subresource GET.
	call(403, "GET", "models", "", "", false, "1", "1")
	call(405, "HEAD", "models", "", "", false)
	call(403, "POST", "models/login", account, "", false)
	call(403, "GET", "models/accounts", "", origin, false)
	call(403, "POST", "models/connect", `{"account":"personal","setup":true}`, origin, false)
	call(403, "POST", "models/connect", `{"account":"personal","setup":true}`, "", true)
	call(403, "POST", "models/logout", account, "https://example.test", false)
	call(403, "POST", "runs/missing/model", command, "", false)
	call(400, "POST", "models/login", `{"account":"lab","key":"user-input"}`, origin, false)
	call(400, "POST", "runs/missing/model", command[:len(command)-1]+`,"prompt":"forged"}`, origin, false)
	call(400, "POST", "models/login", account, origin, false) // Local accounts do not use ChatGPT sign-in.
	call(403, "POST", "models/logout", `{"account":"remote"}`, origin, false)
	call(404, "POST", "models/logout", `{"account":"missing"}`, origin, false)
	call(404, "POST", "runs/missing/model", command, origin, false)
	if n := discoveries.Load(); n != 0 {
		t.Fatalf("discovered a catalog without an explicit request: %d", n)
	}
	accounts := call(200, "GET", "models", "", "", false, "1")
	var list []model.Account
	if err := json.Unmarshal(accounts.Body.Bytes(), &list); err != nil || len(list) != 2 ||
		!slices.ContainsFunc(list, func(a model.Account) bool { return a.Account == "lab" && a.Status == "ready" }) ||
		!slices.ContainsFunc(list, func(a model.Account) bool {
			return a.Account == "remote" && a.Status == "disabled" && a.Binding == "" && len(a.Models) == 0
		}) {
		t.Fatalf("browser catalog: %s (%v)", accounts.Body, err)
	}
	if n := discoveries.Load(); n != 1 {
		t.Fatalf("explicit catalog request made %d discoveries", n)
	}
	// Signing out an already absent session is idempotent and stays local.
	connected := strings.Replace(config, `"profile":"local"`, `"profile":"connected"`, 1)
	if err := home.Atomic(root, "models.json", []byte(connected)); err != nil {
		t.Fatal(err)
	}
	call(204, "POST", "models/logout", `{"account":"remote"}`, origin, false)
	// A credential-like value in malformed private config must not be sent to clients.
	if err := home.Atomic(root, "models.json", []byte(`{"profile":"private-sentinel"}`)); err != nil {
		t.Fatal(err)
	}
	if got := call(500, "GET", "models", "", "", true).Body.String(); got != "Internal Server Error\n" {
		t.Fatalf("catalog error leaked config: %q", got)
	}
}
