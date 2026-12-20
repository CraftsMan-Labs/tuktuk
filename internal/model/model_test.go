package model

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/home"
	"tuktuk/internal/siwc"
)

const (
	localCatalog = `{"data":[{"id":"demo"},{"id":"ungranted"}]}`
	localTurn    = `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":" local greeting\n"}]}]}`
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func wireResponse(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func testRoot(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func writeConfig(t *testing.T, root *os.Root, c config) {
	t.Helper()
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := home.Atomic(root, configName, data); err != nil {
		t.Fatal(err)
	}
}

func assertTurn(t *testing.T, body io.Reader, stream bool) {
	t.Helper()
	var req map[string]jsontext.Value
	if err := json.UnmarshalRead(body, &req); err != nil {
		t.Error(err)
		return
	}
	if string(req["model"]) != `"demo"` || string(req["store"]) != `false` || string(req["stream"]) != fmt.Sprint(stream) {
		t.Errorf("unexpected request: %s", req)
	}
	var input []turnInput
	if err := json.Unmarshal(req["input"], &input); err != nil || !slices.Equal(input, []turnInput{{Role: "user", Content: "Static\ninput only!"}}) {
		t.Errorf("unexpected input: %s (%v)", req["input"], err)
	}
	for key := range req {
		switch key {
		case "model", "input", "store", "stream":
		case "max_output_tokens":
			if stream {
				t.Error("ChatGPT received an unsupported output limit field")
			}
		default:
			t.Errorf("unexpected field %q", key)
		}
	}
}

func TestLocalInferenceRequiresFreshGrantedModel(t *testing.T) {
	var gets, posts atomic.Int32
	var catalogOnlyOther atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("local provider received authorization")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/models":
			gets.Add(1)
			if catalogOnlyOther.Load() {
				io.WriteString(w, `{"data":[{"id":"ungranted"}]}`)
			} else {
				io.WriteString(w, localCatalog)
			}
		case "POST /v1/responses":
			posts.Add(1)
			assertTurn(t, r.Body, false)
			io.WriteString(w, localTurn)
		default:
			t.Error("unexpected local request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	root := testRoot(t)
	writeConfig(t, root, config{Accounts: map[string]grant{
		"lab": {Mode: "local", URL: srv.URL + "/v1/", Models: []string{"demo"}},
	}})
	ctx := context.Background()
	list, err := List(ctx, root)
	if err != nil || len(list) != 1 || list[0].Status != "ready" || list[0].Identity != "local" || !ValidBinding(list[0].Binding) || !slices.Equal(list[0].Models, []string{"demo"}) {
		t.Fatalf("list = %+v, %v", list, err)
	}
	const prompt = "Static\ninput only!"
	if _, err := Infer(ctx, root, TextRequest{Account: "lab", Model: "ungranted", Prompt: prompt, Binding: list[0].Binding}); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("ungranted model: %v", err)
	}
	if gets.Load() != 1 || posts.Load() != 0 {
		t.Fatal("ungranted model caused network activity")
	}
	if _, err := Infer(ctx, root, TextRequest{Account: "lab", Model: "demo", Prompt: prompt, Binding: strings.Repeat("0", 64)}); !errors.Is(err, ErrBinding) {
		t.Fatalf("stale approval: %v", err)
	}
	catalogOnlyOther.Store(true)
	if _, err := Infer(ctx, root, TextRequest{Account: "lab", Model: "demo", Prompt: prompt, Binding: list[0].Binding}); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("removed model: %v", err)
	}
	if posts.Load() != 0 {
		t.Fatal("stale/disappeared model dispatched an inference")
	}
	catalogOnlyOther.Store(false)
	if out, err := Infer(ctx, root, TextRequest{Account: "lab", Model: "demo", Prompt: prompt, Binding: list[0].Binding}); err != nil || out.Text != " local greeting\n" {
		t.Fatalf("infer = %q, %v", out.Text, err)
	}
	if gets.Load() != 4 || posts.Load() != 1 {
		t.Fatalf("catalog requests %d; inference requests %d", gets.Load(), posts.Load())
	}
}

func TestDefaultLocalProfileDoesNotTouchCloud(t *testing.T) {
	root := testRoot(t)
	writeConfig(t, root, config{Accounts: map[string]grant{
		"api":  {Mode: "api", Key: "synthetic-key", Models: []string{"demo"}},
		"plan": {Mode: "chatgpt", Models: []string{"demo"}},
	}})
	s := service{
		transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("blocked profile performed a network request")
			return nil, nil
		}),
		token: func(context.Context, *os.Root, string, func() bool) (string, string, error) {
			t.Fatal("blocked profile touched SIWC session")
			return "", "", nil
		},
	}
	ctx := context.Background()
	list, err := s.list(ctx, root)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	for _, a := range list {
		if a.Status != "disabled" || a.Binding != "" || a.Identity != "" || len(a.Models) != 0 {
			t.Fatalf("cloud status leaked access: %+v", a)
		}
		if _, err := s.infer(ctx, root, TextRequest{Account: a.Account, Model: "demo", Prompt: "test", Binding: strings.Repeat("0", 64)}); !errors.Is(err, ErrDisabled) {
			t.Fatalf("%s was not blocked: %v", a.Account, err)
		}
	}
	if _, err := Login(root, "plan"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("login: %v", err)
	}
	if err := Logout(root, "plan"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("logout: %v", err)
	}
	if _, err := root.Stat(secretName); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("disabled API account unexpectedly initialized a credential fingerprint: %v", err)
	}
}

func TestAPIRotationAndInFlightProfileChangePreventDispatch(t *testing.T) {
	root := testRoot(t)
	c := config{Profile: "connected", Accounts: map[string]grant{
		"api": {Mode: "api", Key: "first-synthetic-key", Models: []string{"demo"}},
		"lab": {Mode: "local", URL: "http://127.0.0.1:1234/v1", Models: []string{"demo"}},
	}}
	writeConfig(t, root, c)
	var calls []string
	var switchProfile bool
	s := service{transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls = append(calls, req.Method+" "+req.URL.String())
		if req.URL.String() == openAIBase+"/models" {
			if req.Header.Get("Authorization") != "Bearer "+c.Accounts["api"].Key {
				t.Error("wrong API credential")
			}
			if switchProfile {
				c.Profile = "local"
				writeConfig(t, root, c)
			}
		}
		if req.Method == http.MethodPost {
			assertTurn(t, req.Body, false)
			return wireResponse(http.StatusBadGateway, `{"error":"first-synthetic-key"}`)
		}
		return wireResponse(http.StatusOK, localCatalog)
	})}
	ctx := context.Background()
	list, err := s.list(ctx, root)
	if err != nil || len(list) != 2 || list[0].Status != "ready" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	first := list[0]
	public, err := json.Marshal(first)
	if err != nil || strings.Contains(string(public), c.Accounts["api"].Key) {
		t.Fatal("public account contains credential")
	}
	opened, err := os.OpenRoot(root.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	again, err := s.list(ctx, opened)
	if err != nil || again[0].Binding != first.Binding || again[0].Identity != first.Identity {
		t.Fatal("unchanged API identity did not survive reopening the root")
	}
	c.Accounts["api"] = grant{Mode: "api", Key: "second-synthetic-key", Models: []string{"demo"}}
	writeConfig(t, root, c)
	const prompt = "Static\ninput only!"
	calls = nil
	if _, err := s.infer(ctx, root, TextRequest{Account: "api", Model: "demo", Prompt: prompt, Binding: first.Binding}); !errors.Is(err, ErrBinding) || !slices.Equal(calls, []string{"GET " + openAIBase + "/models"}) {
		t.Fatalf("rotated key: calls %v, error %v", calls, err)
	}
	fresh, err := s.list(ctx, root)
	if err != nil || fresh[0].Identity == first.Identity || fresh[0].Binding == first.Binding {
		t.Fatal("credential rotation did not invalidate the previous approval")
	}
	calls = nil
	if _, err := s.infer(ctx, root, TextRequest{Account: "api", Model: "demo", Prompt: prompt, Binding: fresh[0].Binding}); !errors.Is(err, ErrUncertain) || strings.Contains(err.Error(), "first-synthetic-key") {
		t.Fatalf("unexpected failure reporting: %v", err)
	}
	if !slices.Equal(calls, []string{"GET " + openAIBase + "/models", "POST " + openAIBase + "/responses"}) {
		t.Fatalf("inference retried or fell back: %v", calls)
	}
	switchProfile = true
	calls = nil
	if _, err := s.infer(ctx, root, TextRequest{Account: "api", Model: "demo", Prompt: prompt, Binding: fresh[0].Binding}); !errors.Is(err, ErrDisabled) || !slices.Equal(calls, []string{"GET " + openAIBase + "/models"}) {
		t.Fatalf("profile disabled during discovery: calls %v, error %v", calls, err)
	}
}

func TestChatGPTUsesVisibleCatalogAndSameCredential(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root := testRoot(t)
	writeConfig(t, root, config{Profile: "connected", Accounts: map[string]grant{
		"plan": {Mode: "chatgpt", Models: []string{"demo", "gpt-first", "hidden"}},
	}})
	const catalog = `{"models":[{"slug":"gpt-first","display_name":"First choices","visibility":"list"},{"slug":"hidden","visibility":"hide"},{"slug":"ungranted","visibility":"list"},{"slug":"demo","display_name":"Demo display","visibility":"list"},{"slug":"demo","visibility":"list"}]}`
	var posts int
	var tokenCalls int
	var rotateAt int
	var denied bool
	s := service{
		token: func(_ context.Context, _ *os.Root, account string, allowed func() bool) (string, string, error) {
			if account != "plan" {
				t.Fatal("wrong account")
			}
			if !allowed() {
				t.Fatal("policy guard rejected the current grant")
			}
			tokenCalls++
			if denied {
				return "", "opaque-subject", fmt.Errorf("%w: fixture-secret", siwc.ErrConsentRequired)
			}
			if tokenCalls == rotateAt {
				return "rotated-token", "opaque-subject", nil
			}
			return "fixture-secret", "opaque-subject", nil
		},
		transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("Authorization") != "Bearer fixture-secret" {
				t.Error("catalog and inference did not use the same access token")
			}
			switch req.Method + " " + req.URL.String() {
			case "GET " + openAIBase + "/models":
				return wireResponse(http.StatusOK, catalog)
			case "POST " + openAIBase + "/responses":
				posts++
				if req.Header.Get("Accept") != "text/event-stream" {
					t.Error("ChatGPT request did not ask for SSE")
				}
				assertTurn(t, req.Body, true)
				return wireResponse(http.StatusOK, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\ndata: {\"type\":\"response.completed\"}\n\n")
			default:
				t.Fatal("unexpected request", req.Method, req.URL)
				return nil, nil
			}
		}),
	}
	ctx := context.Background()
	list, err := s.list(ctx, root)
	if err != nil || len(list) != 1 || list[0].Identity != "opaque-subject" || !slices.Equal(list[0].Models, []string{"gpt-first", "demo"}) || list[0].Labels["demo"] != "Demo display" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	const prompt = "Static\ninput only!"
	if out, err := s.infer(ctx, root, TextRequest{Account: "plan", Model: "demo", Prompt: prompt, Binding: list[0].Binding}); out.Text != "hello" || err != nil || posts != 1 {
		t.Fatalf("ChatGPT inference: %q, %v, posts %d", out.Text, err, posts)
	}
	var provisional strings.Builder
	if out, err := s.infer(ctx, root, TextRequest{
		Account: "plan", Model: "demo", Binding: list[0].Binding, Chat: true, Prompt: `["Static\ninput only!"]`,
		OnDelta: func(_ context.Context, text string) { provisional.WriteString(text) },
	}); err != nil || out.Text != "hello" || provisional.String() != "hello" || posts != 2 {
		t.Fatalf("ChatGPT chat: output %q, provisional %q, posts %d, %v", out.Text, provisional.String(), posts, err)
	}
	rotateAt = tokenCalls + 2 // Change token after the catalog but before POST.
	if _, err := s.infer(ctx, root, TextRequest{Account: "plan", Model: "demo", Prompt: prompt, Binding: list[0].Binding}); !errors.Is(err, ErrBinding) || posts != 2 {
		t.Fatalf("credential changed while discovering models: %v, posts %d", err, posts)
	}
	denied = true
	if _, err := s.infer(ctx, root, TextRequest{Account: "plan", Model: "demo", Prompt: prompt, Binding: list[0].Binding}); !errors.Is(err, ErrAuth) || strings.Contains(err.Error(), "fixture-secret") || posts != 2 {
		t.Fatalf("declined consent: %v, posts %d", err, posts)
	}
	declined, err := s.list(ctx, root)
	if err != nil || len(declined) != 1 || declined[0].Status != "consent-required" || declined[0].Binding != "" || len(declined[0].Models) != 0 {
		t.Fatalf("consent-disabled catalog = %+v, %v", declined, err)
	}
}

func TestDeploymentCeilingsDoNotReachForbiddenServices(t *testing.T) {
	const raw = `{"profile":"connected","accounts":{
		"api":{"mode":"api","key":"synthetic-key","models":["demo"]},
		"lab":{"mode":"local","url":"http://127.0.0.1:1234/v1","models":["demo"],"pii_patterns":["private"]},
		"plan":{"mode":"chatgpt","models":["demo"]}
	}}`
	for _, profile := range []string{"restricted", "air-gapped", "invalid"} {
		t.Run(profile, func(t *testing.T) {
			t.Setenv("TUKTUK_PROFILE", profile)
			root := testRoot(t)
			if err := home.Atomic(root, configName, []byte(raw)); err != nil {
				t.Fatal(err)
			}
			requests := 0
			s := service{
				transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if profile != "restricted" || req.Method != http.MethodGet || req.URL.String() != "http://127.0.0.1:1234/v1/models" {
						t.Fatalf("forbidden provider request: %s %s", req.Method, req.URL)
					}
					requests++
					return wireResponse(http.StatusOK, localCatalog)
				}),
				token: func(context.Context, *os.Root, string, func() bool) (string, string, error) {
					t.Fatal("forbidden profile consulted the ChatGPT session")
					return "", "", nil
				},
			}
			ctx := context.Background()
			denied := func(err error) bool {
				if profile == "invalid" {
					return err != nil
				}
				return errors.Is(err, ErrDisabled)
			}
			list, err := s.list(ctx, root)
			if profile == "invalid" {
				if list != nil || err == nil {
					t.Fatalf("malformed profile discovery: %+v, %v", list, err)
				}
			} else {
				if err != nil || len(list) != 3 {
					t.Fatalf("discovery: %+v, %v", list, err)
				}
				for _, a := range list {
					if profile == "restricted" && a.Account == "lab" {
						if a.Status != "ready" || !ValidBinding(a.Binding) {
							t.Fatalf("approved local discovery: %+v", a)
						}
					} else if a.Status != "disabled" || a.Binding != "" || a.Identity != "" || len(a.Models) != 0 {
						t.Fatalf("forbidden discovery: %+v", a)
					}
				}
			}
			for _, account := range []string{"api", "lab", "plan"} {
				if profile == "restricted" && account == "lab" {
					continue
				}
				if _, err := s.infer(ctx, root, TextRequest{Account: account, Model: "demo", Prompt: "clean", Binding: strings.Repeat("0", 64)}); !denied(err) {
					t.Errorf("%s inference: %v", account, err)
				}
			}
			if _, err := Login(root, "plan"); !denied(err) {
				t.Errorf("login: %v", err)
			}
			if err := Logout(root, "plan"); !denied(err) {
				t.Errorf("logout: %v", err)
			}
			if profile == "restricted" && requests != 1 {
				t.Fatalf("approved local discovery requests: %d", requests)
			}
		})
	}
}

func TestChatGPTRefreshGuardObservesDeploymentChange(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root := testRoot(t)
	writeConfig(t, root, config{Profile: "connected", Accounts: map[string]grant{
		"plan": {Mode: "chatgpt", Models: []string{"demo"}},
	}})
	s := service{
		transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("profile changed before refresh but discovery reached the provider")
			return nil, nil
		}),
		token: func(_ context.Context, _ *os.Root, _ string, allowed func() bool) (string, string, error) {
			t.Setenv("TUKTUK_PROFILE", "restricted")
			if allowed() {
				t.Fatal("profile changed before refresh but refresh was still allowed")
			}
			return "", "", siwc.ErrSignInRequired
		},
	}
	list, err := s.list(context.Background(), root)
	if err != nil || len(list) != 1 || list[0].Status != "disabled" || list[0].Binding != "" {
		t.Fatalf("discovery after refresh ceiling change: %+v, %v", list, err)
	}
}
