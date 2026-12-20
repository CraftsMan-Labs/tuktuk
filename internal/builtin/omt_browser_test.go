package builtin

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestOMTBrowserRestrictsOriginAndBindsReviewedElement(t *testing.T) {
	const pageURL = "http://127.0.0.1:8080/fixture"
	var lock sync.Mutex
	var creates, deletes, clicks, readBodies int
	var typed string
	location, element := "about:blank", "first-element"
	windows := []string{"disposable-window"}
	img := image.NewGray(image.Rect(0, 0, 2, 2))
	img.SetGray(1, 1, color.Gray{Y: 255})
	var screenshot bytes.Buffer
	if err := png.Encode(&screenshot, img); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lock.Lock()
		defer lock.Unlock()
		if r.Header.Get("Authorization") != "Bearer test-browser-service-token" {
			t.Error("WebDriver request did not use the approved credential")
		}
		var value any
		switch r.Method + " " + r.URL.Path {
		case "POST /wd/session":
			creates++
			value = map[string]string{"sessionId": "test-session"}
		case "DELETE /wd/session/test-session":
			deletes++
		case "GET /wd/session/test-session/window/handles":
			value = windows
		case "GET /wd/session/test-session/url":
			value = location
		case "POST /wd/session/test-session/url":
			var request struct{ URL string }
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.URL != pageURL {
				t.Errorf("WebDriver received an unapproved navigation: %+v %v", request, err)
			}
			location = request.URL
		case "GET /wd/session/test-session/title":
			value = "Fixture"
		case "POST /wd/session/test-session/elements":
			var request struct{ Value string }
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			id := element
			if request.Value == "body" {
				id = "body-element"
			}
			value = []map[string]string{{"element-6066-11e4-a52e-4f735466cecf": id}}
		case "GET /wd/session/test-session/element/first-element/text", "GET /wd/session/test-session/element/second-element/text":
			value = "Fixture button"
		case "GET /wd/session/test-session/element/body-element/text":
			readBodies++
			value = "Rendered fixture: " + typed
		case "POST /wd/session/test-session/element/second-element/click":
			clicks++
		case "POST /wd/session/test-session/element/second-element/value":
			var request struct{ Text string }
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			typed += request.Text
		case "GET /wd/session/test-session/screenshot":
			value = base64.StdEncoding.EncodeToString(screenshot.Bytes())
		default:
			t.Errorf("unexpected WebDriver request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		json.NewEncoder(w).Encode(map[string]any{"value": value})
	}))
	t.Cleanup(server.Close)
	host := Host{Root: connectedTestRoot(t)}
	connectedTestConfig(t, host.Root, "omt-browser.json", browserConfig{
		Endpoint: server.URL + "/wd", Browser: "chrome", Isolated: true,
		Token: "test-browser-service-token", Origins: []string{"http://127.0.0.1:8080"},
	})
	setOMTBrowserEnabled(host, true)
	t.Cleanup(func() { setOMTBrowserEnabled(host, false) })
	run := func(action Action, input string) (Page, error) {
		return openOMTBrowser(t.Context(), host, Request{Op: action.Op, Key: action.Key, Input: input})
	}
	mustRun := func(action Action, input string) Page {
		t.Helper()
		page, err := run(action, input)
		if err != nil {
			t.Fatalf("%s: %v", action.Op, err)
		}
		return page
	}
	review := func(page Page, op, input string) Action {
		t.Helper()
		return connectedTestAction(t, mustRun(connectedTestAction(t, page, op), input), "apply")
	}
	page := mustRun(Action{Op: "open"}, "")
	start := review(page, "review-start", "")
	lock.Lock()
	beforeStart := creates
	lock.Unlock()
	if beforeStart != 0 {
		t.Fatal("opening or reviewing started a browser without approval")
	}
	page = mustRun(start, "")
	if replay := mustRun(start, ""); replay.Text != page.Text {
		t.Fatal("duplicate approval did not recover its result")
	}
	navigate := connectedTestAction(t, page, "review-navigate")
	if _, err := run(navigate, "http://127.0.0.1:8081/fixture"); err == nil {
		t.Fatal("navigation accepted the wrong origin port")
	}
	page = mustRun(review(page, "review-navigate", pageURL), "")
	click := review(page, "review-click", "#button")
	lock.Lock()
	element = "second-element"
	lock.Unlock()
	page = mustRun(click, "")
	if !strings.Contains(page.Text, "reviewed element was replaced") {
		t.Fatalf("replaced element was not rejected: %q", page.Text)
	}
	click = review(page, "review-click", "#button")
	page = mustRun(click, "")
	mustRun(click, "")
	if _, err := run(connectedTestAction(t, page, "review-type"), `{"selector":"#field","text":"\ue007"}`); err == nil {
		t.Fatal("typing accepted a WebDriver Enter key")
	}
	page = mustRun(review(page, "review-type", `{"selector":"#field","text":"sample"}`), "")
	page = mustRun(connectedTestAction(t, page, "inspect"), "")
	if !strings.Contains(page.Context, "Rendered fixture: sample") {
		t.Fatalf("inspection did not include rendered text: %q", page.Context)
	}
	page = mustRun(review(page, "review-capture", ""), "")
	if !strings.Contains(page.Text, "2 × 2 PNG") {
		t.Fatalf("capture did not render a bounded preview: %q", page.Text)
	}
	lock.Lock()
	location = "https://unapproved.example/redirect"
	lock.Unlock()
	page = mustRun(connectedTestAction(t, page, "inspect"), "")
	if page.Context != "" || !strings.Contains(page.Text, "outside approved origins") {
		t.Fatalf("inspection exposed an unapproved location: %q", page.Text)
	}
	lock.Lock()
	location = pageURL
	windows = append(windows, "unexpected-window")
	lock.Unlock()
	page = mustRun(connectedTestAction(t, page, "inspect"), "")
	if page.Context != "" || !strings.Contains(page.Text, "exactly one disposable browser window") {
		t.Fatalf("inspection exposed a session with another window: %q", page.Text)
	}
	setOMTBrowserEnabled(host, false)
	if _, err := run(Action{Op: "open"}, ""); err != ErrDisabled {
		t.Fatalf("revoked access remained usable: %v", err)
	}
	lock.Lock()
	defer lock.Unlock()
	if creates != 1 || deletes != 1 || clicks != 1 || readBodies != 1 || typed != "sample" {
		t.Fatalf("WebDriver effects were duplicated, stale, or not revoked: creates=%d deletes=%d clicks=%d body reads=%d typed=%q", creates, deletes, clicks, readBodies, typed)
	}
}
