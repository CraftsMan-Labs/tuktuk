package effect_test

import (
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"tuktuk/internal/effect"
)

const validConfig = `{"notify":{"url":"http://127.1.2.3:9901/v1/notify/","strategy":"idempotent","ttlSeconds":300},"inspect":{"url":"http://127.0.0.1:8080/","strategy":"verify"},"review":{"url":"http://127.0.0.1:8080/review","strategy":"manual"}}`

func testRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root, filepath.Join(dir, "effects.json")
}

func TestLoadPrivateGrants(t *testing.T) {
	root, file := testRoot(t)
	if got, err := effect.Load(root); err != nil || len(got) != 0 {
		t.Fatalf("optional registry: %v, %v", got, err)
	}
	if err := os.WriteFile(file, []byte(validConfig), 0600); err != nil {
		t.Fatal(err)
	}
	want := effect.Registry{
		"notify":  {URL: "http://127.1.2.3:9901/v1/notify/", Strategy: "idempotent", TTLSeconds: 300},
		"inspect": {URL: "http://127.0.0.1:8080/", Strategy: "verify"},
		"review":  {URL: "http://127.0.0.1:8080/review", Strategy: "manual"},
	}
	if got, err := effect.Load(root); err != nil || !maps.Equal(got, want) {
		t.Fatalf("got %v, %v; want %v", got, err, want)
	}
}

func TestLoadRejectsUnsafeFiles(t *testing.T) {
	for _, name := range []string{"world-readable", "group-write", "symlink", "dangling-symlink", "hardlink", "directory", "fifo"} {
		t.Run(name, func(t *testing.T) {
			root, file := testRoot(t)
			other := file + ".other"
			if name == "symlink" || name == "hardlink" {
				if err := os.WriteFile(other, []byte(validConfig), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var err error
			switch name {
			case "world-readable":
				err = os.WriteFile(file, []byte(validConfig), 0600)
				if err == nil {
					err = os.Chmod(file, 0644)
				}
			case "group-write":
				err = os.WriteFile(file, []byte(validConfig), 0600)
				if err == nil {
					err = os.Chmod(file, 0620)
				}
			case "symlink", "dangling-symlink":
				err = os.Symlink(filepath.Base(other), file)
			case "hardlink":
				err = os.Link(other, file)
			case "directory":
				err = os.Mkdir(file, 0700)
			case "fifo":
				err = syscall.Mkfifo(file, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := effect.Load(root); err == nil {
				t.Fatalf("accepted %s effects.json", name)
			}
		})
	}
}

func TestLoadRejectsInvalidGrants(t *testing.T) {
	for name, data := range map[string]string{
		"null":             `null`,
		"trailing":         validConfig + `{}`,
		"oversized":        validConfig + strings.Repeat(" ", 64<<10),
		"unknown field":    strings.Replace(validConfig, `"ttlSeconds":300`, `"ttlSeconds":300,"token":"secret"`, 1),
		"duplicate field":  strings.Replace(validConfig, `"ttlSeconds":300`, `"ttlSeconds":1,"ttlSeconds":300`, 1),
		"duplicate grant":  strings.Replace(validConfig, `"inspect"`, `"notify"`, 1),
		"bad id":           strings.Replace(validConfig, `"notify"`, `"not/ify"`, 1),
		"unknown strategy": strings.Replace(validConfig, `"idempotent"`, `"other"`, 1),
		"missing ttl":      strings.Replace(validConfig, `,"ttlSeconds":300`, ``, 1),
		"zero ttl":         strings.Replace(validConfig, `"ttlSeconds":300`, `"ttlSeconds":0`, 1),
		"negative ttl":     strings.Replace(validConfig, `"ttlSeconds":300`, `"ttlSeconds":-1`, 1),
		"unbounded ttl":    strings.Replace(validConfig, `"ttlSeconds":300`, `"ttlSeconds":86401`, 1),
		"irrelevant ttl":   strings.Replace(validConfig, `"idempotent"`, `"verify"`, 1),
		"zero verify ttl":  strings.Replace(validConfig, `"strategy":"verify"`, `"strategy":"verify","ttlSeconds":0`, 1),
		"null manual ttl":  strings.Replace(validConfig, `"strategy":"manual"`, `"strategy":"manual","ttlSeconds":null`, 1),
		"null idem ttl":    strings.Replace(validConfig, `"ttlSeconds":300`, `"ttlSeconds":null`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			root, file := testRoot(t)
			if err := os.WriteFile(file, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := effect.Load(root); err == nil {
				t.Fatalf("accepted %s", name)
			}
		})
	}
}

func TestTargetRejectsNonLoopbackOrAmbiguousURLs(t *testing.T) {
	for _, url := range []string{
		"https://127.0.0.1:9901/notify", "http://localhost:9901/notify",
		"http://0.0.0.0:9901/notify", "http://128.0.0.1:9901/notify",
		"http://2130706433:9901/notify", "http://127.000.0.1:9901/notify",
		"http://[::1]:9901/notify", "http://[::ffff:127.0.0.1]:9901/notify",
		"http://127.0.0.1/notify", "http://127.0.0.1:0/notify", "http://127.0.0.1:65536/notify",
		"http://user@127.0.0.1:9901/notify", "http://127.0.0.1:9901",
		"http://127.0.0.1:9901/notify?", "http://127.0.0.1:9901/notify#",
		"http://127.0.0.1:9901/a//notify", "http://127.0.0.1:9901/a/../notify",
		"http://127.0.0.1:9901/a/./notify", "http://127.0.0.1:9901/%6eotify",
	} {
		if (effect.Target{URL: url, Strategy: "manual"}).Valid() {
			t.Errorf("accepted invalid URL %q", url)
		}
	}
}

const payload = `{"case":42,"text":"exact spacing inside strings"}`

type request struct {
	method, path, body, effectKey, idempotencyKey, contentType string
}

func post(strategy string) request {
	var idempotencyKey string
	if strategy == "idempotent" {
		idempotencyKey = "stable-key"
	}
	return request{"POST", "/notify", payload, "stable-key", idempotencyKey, "application/json"}
}

var get = request{"GET", "/notify", "", "stable-key", "", ""}

func receiver(t *testing.T, serve http.HandlerFunc) (string, func(...request)) {
	t.Helper()
	var mu sync.Mutex
	var requests []request
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading request: %v", err)
		}
		mu.Lock()
		requests = append(requests, request{r.Method, r.URL.Path, string(b), r.Header.Get("X-TukTuk-Effect"), r.Header.Get("Idempotency-Key"), r.Header.Get("Content-Type")})
		mu.Unlock()
		serve(w, r)
	}))
	t.Cleanup(s.Close)
	return s.URL + "/notify", func(want ...request) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(requests, want) {
			t.Errorf("receiver got %+v, want %+v", requests, want)
		}
	}
}

func intent(url, strategy string) (effect.Registry, effect.Intent, []byte, func() time.Time) {
	target := effect.Target{URL: url, Strategy: strategy}
	if strategy == "idempotent" {
		target.TTLSeconds = 300
	}
	created := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	body := []byte(payload)
	i := effect.Intent{Action: "notify", Target: target, Digest: fmt.Sprintf("%x", sha256.Sum256(body)), Key: "stable-key", CreatedAt: created}
	return effect.Registry{"notify": target}, i, body, created.Add(time.Second).UTC
}

func TestDispatchAcceptedBeforeAck(t *testing.T) {
	for _, strategy := range []string{"idempotent", "verify", "manual"} {
		t.Run(strategy, func(t *testing.T) {
			var receipts sync.Map
			var applied atomic.Int32
			url, assertRequests := receiver(t, func(w http.ResponseWriter, r *http.Request) {
				key := r.Header.Get("X-TukTuk-Effect")
				if r.Method == http.MethodGet {
					if _, exists := receipts.Load(key); exists {
						w.WriteHeader(http.StatusNoContent)
					} else {
						w.WriteHeader(http.StatusNotFound)
					}
					return
				}
				if _, exists := receipts.LoadOrStore(key, true); exists {
					w.WriteHeader(http.StatusOK)
					return
				}
				applied.Add(1)
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Errorf("dropping the receipt: %v", err)
					return
				}
				conn.Close()
			})
			registry, i, body, clock := intent(url, strategy)
			if registry.Dispatch(t.Context(), i, body, false, clock, nil) {
				t.Fatal("missing acknowledgement confirmed acceptance")
			}
			assertRequests(post(strategy))
			if got := registry.Dispatch(t.Context(), i, body, true, clock, allowResend); got != (strategy != "manual") {
				t.Fatalf("recovery confirmation = %v for %q", got, strategy)
			}
			switch strategy {
			case "idempotent":
				assertRequests(post(strategy), post(strategy))
			case "verify":
				assertRequests(post(strategy), get)
			case "manual":
				assertRequests(post(strategy))
			}
			if got := applied.Load(); got != 1 {
				t.Errorf("receiver applied effect %d times", got)
			}
		})
	}
}

func TestDispatchHTTPStatuses(t *testing.T) {
	for _, status := range []int{200, 201, 202, 204, 206, 403, 404, 409, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			for _, method := range []string{http.MethodPost, http.MethodGet} {
				t.Run(method, func(t *testing.T) {
					url, assertRequests := receiver(t, func(w http.ResponseWriter, r *http.Request) {
						if method == http.MethodGet && r.Method == http.MethodPost {
							w.WriteHeader(http.StatusCreated)
						} else {
							w.WriteHeader(status)
						}
					})
					registry, i, body, clock := intent(url, "verify")
					recovery := method == http.MethodGet
					want := status == 200 || status == 204 || (!recovery && status == 201) || (recovery && status == 404)
					if got := registry.Dispatch(t.Context(), i, body, recovery, clock, allowResend); got != want {
						t.Errorf("confirmation = %v, want %v", got, want)
					}
					switch {
					case !recovery:
						assertRequests(post("verify"))
					case status == 404:
						assertRequests(get, post("verify"))
					default:
						assertRequests(get)
					}
				})
			}
		})
	}
}

func TestDispatchDeploymentCeiling(t *testing.T) {
	for _, tc := range []struct {
		profile string
		allowed bool
	}{
		{"connected", true},
		{"restricted", true},
		{"air-gapped", false},
		{"airgapped", false},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			t.Setenv("TUKTUK_PROFILE", tc.profile)
			url, assertRequests := receiver(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.WriteHeader(http.StatusNotFound)
				} else {
					w.WriteHeader(http.StatusNoContent)
				}
			})
			registry, i, body, clock := intent(url, "verify")
			for _, recovery := range []bool{false, true} {
				if got := registry.Dispatch(t.Context(), i, body, recovery, clock, allowResend); got != tc.allowed {
					t.Errorf("dispatch with recovery=%v: got %v, want %v", recovery, got, tc.allowed)
				}
			}
			if tc.allowed {
				assertRequests(post("verify"), get, post("verify"))
			} else {
				assertRequests()
			}
		})
	}
}

func TestDispatchDoesNotFollowRedirects(t *testing.T) {
	url, assertRequests := receiver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusSeeOther)
	})
	registry, i, body, clock := intent(url, "verify")
	if registry.Dispatch(t.Context(), i, body, false, clock, nil) || registry.Dispatch(t.Context(), i, body, true, clock, allowResend) {
		t.Fatal("confirmed an effect through a redirect")
	}
	assertRequests(post("verify"), get)
}

func TestDispatchRechecksPinnedGrantAndWindow(t *testing.T) {
	url, assertRequests := receiver(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	registry, i, body, clock := intent(url, "idempotent")
	for name, target := range map[string]effect.Target{
		"destination": {URL: url + "-changed", Strategy: "idempotent", TTLSeconds: 300},
		"strategy":    {URL: url, Strategy: "verify"},
		"ttl":         {URL: url, Strategy: "idempotent", TTLSeconds: 301},
	} {
		if (effect.Registry{i.Action: target}).Dispatch(t.Context(), i, body, true, clock, nil) {
			t.Errorf("confirmed with changed %s", name)
		}
	}
	if (effect.Registry{}).Dispatch(t.Context(), i, body, false, clock, nil) {
		t.Error("confirmed without a grant")
	}
	if registry.Dispatch(t.Context(), i, []byte(`{"case":43}`), false, clock, nil) {
		t.Error("confirmed different bytes than the pinned digest")
	}
	upper := i
	upper.Digest = strings.ToUpper(i.Digest)
	if registry.Dispatch(t.Context(), upper, body, true, clock, nil) {
		t.Error("confirmed a noncanonical digest")
	}
	expiry := i.CreatedAt.Add(300 * time.Second)
	for _, instant := range []time.Time{i.CreatedAt.Add(-time.Nanosecond), expiry, expiry.Add(time.Nanosecond)} {
		if registry.Dispatch(t.Context(), i, body, true, instant.UTC, nil) {
			t.Errorf("confirmed outside the dedup window at %s", instant)
		}
	}
	assertRequests()
	if !registry.Dispatch(t.Context(), i, body, true, expiry.Add(-time.Second).UTC, nil) {
		t.Error("did not recover within the dedup window")
	}
	assertRequests(post("idempotent"))
}

func TestDispatchBoundsRetryByDedupWindow(t *testing.T) {
	cancelled := make(chan struct{}, 1)
	url, assertRequests := receiver(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
			select {
			case cancelled <- struct{}{}:
			default:
			}
		case <-time.After(2 * time.Second):
			w.WriteHeader(http.StatusGatewayTimeout)
		}
	})
	registry, i, body, _ := intent(url, "idempotent")
	clock := i.CreatedAt.Add(300*time.Second - 500*time.Millisecond).UTC
	started := time.Now()
	if registry.Dispatch(t.Context(), i, body, true, clock, nil) {
		t.Error("an unanswered POST confirmed acceptance")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("POST outlasted the remaining 500 ms dedup window: %s", elapsed)
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Error("receiver connection remained open past the dedup window")
	}
	assertRequests(post("idempotent"))
}

func allowResend() bool { return true }

func TestVerifyRecoveryReauthorizesBeforeResending(t *testing.T) {
	var revoked atomic.Bool
	url, assertRequests := receiver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			revoked.Store(true)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	registry, i, body, clock := intent(url, "verify")
	if registry.Dispatch(t.Context(), i, body, true, clock, func() bool { return !revoked.Load() }) {
		t.Fatal("effect was confirmed after the verification receiver revoked the grant")
	}
	assertRequests(get)
	if registry.Dispatch(t.Context(), i, body, true, clock, nil) {
		t.Fatal("effect was confirmed without a current grant check")
	}
	assertRequests(get, get)
}
