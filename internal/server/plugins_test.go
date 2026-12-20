package server

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tuktuk/internal/home"
)

func TestPluginReviewPinsCurrentCard(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	t.Setenv("TUKTUK_PROFILE", "connected")
	if err := home.Dir(root, "imports/notes"); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := home.Atomic(root, "imports/notes/"+name+".json", []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	write("manifest", `{"version":1,"id":"notes","permissions":["ui:inspector"]}`)
	const card = `{"slot":"app.inspector","title":"Notes","text":"reviewed"}`
	write("ui", card)
	secret := home.Token(32)
	h, _, err := newHandler(t.Context(), root, host, secret)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, action string, want int, revisions ...string) string {
		t.Helper()
		r := httptest.NewRequest(method, "/api/plugins/notes/"+action, nil)
		r.Host = host
		r.Header.Set("Authorization", "Bearer "+secret)
		for _, value := range revisions {
			r.Header.Add("X-TukTuk-Revision", value)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s got %d, want %d: %s", action, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	preview := func(state string) string {
		t.Helper()
		var result struct {
			Revision string `json:"revision"`
			State    string `json:"state"`
		}
		if err := json.Unmarshal([]byte(call(http.MethodGet, "preview", 200)), &result); err != nil || result.State != state || result.Revision == "" {
			t.Fatalf("expected %s card, got %+v", state, result)
		}
		return result.Revision
	}
	first := preview("inactive")
	write("ui", strings.Replace(card, "reviewed", "different", 1))
	call("POST", "enable", 409, first)
	current := preview("inactive")
	call("POST", "enable", 400, current, current)
	call("POST", "enable", 200, current)
	active := preview("enabled")
	call("POST", "disable", 400)
	call("POST", "disable", 200, active)
	call("POST", "remove", 409, active)
	call("POST", "remove", 200, preview("disabled"))
}
