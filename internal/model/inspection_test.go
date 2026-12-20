package model

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/home"
)

func TestRestrictedInspectionUsesOnlySelectedAccount(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "restricted")
	const email = "Contact fictitious.person@example.test"
	const ssn = "Fixture SSN: 000-12-3456"
	const clean = "Static\ninput only!"
	receiver := func(wantPrompt string) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
		var gets, posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /v1/models":
				gets.Add(1)
				io.WriteString(w, localCatalog)
			case "POST /v1/responses":
				posts.Add(1)
				var turn turnRequest
				if err := json.UnmarshalRead(r.Body, &turn); err != nil {
					t.Error(err)
				} else if turn.Model != "demo" || turn.Input[0] != (turnInput{Role: "user", Content: wantPrompt}) || turn.Store {
					t.Errorf("unexpected inspected request: %+v", turn)
				}
				io.WriteString(w, localTurn)
			default:
				t.Errorf("unexpected receiver request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)
		return srv, &gets, &posts
	}
	a, aGets, aPosts := receiver(clean)
	b, bGets, bPosts := receiver(email)
	root := testRoot(t)
	raw := fmt.Sprintf(`{"profile":"connected","accounts":{
		"a-email":{"mode":"local","url":%q,"models":["demo"],"pii_patterns":["(?i)[a-z0-9.]+@example\\.test","(?m)^Static\\nflagged input$"]},
		"b-ssn":{"mode":"local","url":%q,"models":["demo"],"pii_patterns":["\\b[0-9]{3}-[0-9]{2}-[0-9]{4}\\b"]},
		"c-unconfigured":{"mode":"local","url":%q,"models":["demo"]}
	}}`, a.URL+"/v1", b.URL+"/v1", a.URL+"/v1")
	if err := home.Atomic(root, configName, []byte(raw)); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	list, err := List(ctx, root)
	if err != nil || len(list) != 3 || list[0].Status != "ready" || list[1].Status != "ready" || list[2].Status != "disabled" || list[2].Binding != "" {
		t.Fatalf("discovery: %+v, %v", list, err)
	}
	for _, tc := range []struct {
		account Account
		prompt  string
	}{{list[0], email}, {list[0], "Static\nflagged input"}, {list[1], ssn}} {
		if out, err := Infer(ctx, root, TextRequest{Account: tc.account.Account, Model: "demo", Prompt: tc.prompt, Binding: tc.account.Binding}); out.Text != "" || !errors.Is(err, ErrSensitiveInput) || strings.Contains(err.Error(), tc.prompt) {
			t.Fatalf("blocked turn = %q, %v", out.Text, err)
		}
	}
	if _, err := Infer(ctx, root, TextRequest{Account: "c-unconfigured", Model: "demo", Prompt: clean, Binding: list[0].Binding}); !errors.Is(err, ErrInspectionRequired) {
		t.Fatalf("missing required rules: %v", err)
	}
	if aGets.Load() != 1 || bGets.Load() != 1 || aPosts.Load() != 0 || bPosts.Load() != 0 {
		t.Fatal("blocked turn caused provider traffic")
	}
	for _, tc := range []struct {
		account Account
		prompt  string
	}{{list[0], clean}, {list[1], email}} {
		if out, err := Infer(ctx, root, TextRequest{Account: tc.account.Account, Model: "demo", Prompt: tc.prompt, Binding: tc.account.Binding}); err != nil || out.Text != " local greeting\n" {
			t.Fatalf("permitted turn = %q, %v", out.Text, err)
		}
	}
	if aGets.Load() != 2 || bGets.Load() != 2 || aPosts.Load() != 1 || bPosts.Load() != 1 {
		t.Fatal("permitted turn reached the wrong endpoint or was retried")
	}
}

func TestInvalidInspectionPolicyFailsClosed(t *testing.T) {
	const prefix = `{"accounts":{"lab":{"mode":"local","url":"http://127.0.0.1:1234/v1","models":["demo"],"pii_patterns":`
	for _, tc := range []struct{ name, rules string }{
		{"null", `null`}, {"empty", `[]`}, {"blank", `[""]`}, {"bad-type", `"secret-rule"`},
		{"bad-syntax", `["secret-rule["]`}, {"oversize-rule", `["` + strings.Repeat("x", 513) + `"]`},
		{"too-many", `["x"` + strings.Repeat(`,"x"`, 32) + `]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TUKTUK_PROFILE", "connected")
			root := testRoot(t)
			if err := home.Atomic(root, configName, []byte(prefix+tc.rules+`}}}`)); err != nil {
				t.Fatal(err)
			}
			s := service{transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				t.Fatal("invalid PII configuration reached a provider")
				return nil, nil
			})}
			ctx := context.Background()
			if list, err := s.list(ctx, root); list != nil || !errors.Is(err, ErrConfig) || strings.Contains(err.Error(), "secret-rule") {
				t.Fatalf("malformed discovery policy: %+v, %v", list, err)
			}
			if _, err := s.infer(ctx, root, TextRequest{Account: "lab", Model: "demo", Prompt: "clean", Binding: strings.Repeat("0", 64)}); !errors.Is(err, ErrConfig) {
				t.Fatalf("malformed inference policy: %v", err)
			}
		})
	}
}

func TestInspectionPolicyChangeDuringDiscoveryPreventsDispatch(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "restricted")
	root := testRoot(t)
	writeRules := func(rule string) {
		t.Helper()
		raw := fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":"http://127.0.0.1:1234/v1","models":["demo"],"pii_patterns":[%q]}}}`, rule)
		if err := home.Atomic(root, configName, []byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	writeRules("private")
	gets := 0
	s := service{transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet {
			t.Fatal("policy was edited during discovery but the stale decision dispatched")
		}
		gets++
		if gets == 2 {
			writeRules("sensitive")
		}
		return wireResponse(http.StatusOK, localCatalog)
	})}
	ctx := context.Background()
	list, err := s.list(ctx, root)
	if err != nil || len(list) != 1 || list[0].Status != "ready" {
		t.Fatalf("discovery: %+v, %v", list, err)
	}
	if _, err := s.infer(ctx, root, TextRequest{Account: "lab", Model: "demo", Prompt: "sensitive", Binding: list[0].Binding}); !errors.Is(err, ErrBinding) {
		t.Fatalf("changed inspection policy: %v", err)
	}
	if _, err := s.infer(ctx, root, TextRequest{Account: "lab", Model: "demo", Prompt: "sensitive", Binding: list[0].Binding}); !errors.Is(err, ErrSensitiveInput) || gets != 2 {
		t.Fatalf("replacement inspection policy: requests %d, error %v", gets, err)
	}
}
