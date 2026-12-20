package server

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
)

func TestWorkspaceBoundary(t *testing.T) {
	h, _ := contractHandler(t, contractHome(t), "operator-code")
	for _, path := range []string{"/sessions", "/sessions/missing", "/activity"} {
		contractResponse(t, h, httptest.NewRequest("GET", "/api/v1"+path, nil), 401)
	}
	login := httptest.NewRequest("POST", "/api/v1/login", strings.NewReader(`{"code":"operator-code"}`))
	login.Header.Set("Origin", origin)
	cookie := contractResponse(t, h, login, 204).Result().Cookies()[0]
	call := func(method, path, body, from string, explicit bool, status int) string {
		t.Helper()
		r := httptest.NewRequest(method, "/api/"+path, strings.NewReader(body))
		r.AddCookie(cookie)
		if from != "" {
			r.Header.Set("Origin", from)
		}
		r.Header.Set("Content-Type", "application/json")
		if explicit {
			r.Header.Set("X-TukTuk-Chat", "1")
		}
		return contractResponse(t, h, r, status).Body.String()
	}
	const pin = `{"commandId":"pin","model":"demo","account":"lab","prompt":"[\"private\"]"}`
	call("POST", "v1/chat", pin, origin, true, 403)
	call("POST", "v1/sessions", pin, "", true, 403)
	call("POST", "v1/sessions", pin, origin, false, 403)
	call("POST", "v1/sessions", pin, "http://127.0.0.1:42", true, 403)
	call("POST", "v1/sessions?summary=1", pin, origin, true, 200)
	call("POST", "v1/runs", `{"planId":"review","input":{},"commandId":"review"}`, origin, false, 200)
	for _, q := range []string{"offset=-1", "limit=0", "limit=101", "q=%ff", "q=a&q=b", "decisions=1"} {
		call("GET", "v1/sessions?"+q, "", "", false, 400)
	}
	if got := call("GET", "v1/sessions", "", "", false, 200); strings.Contains(got, "private") {
		t.Fatal("pending chat resumable")
	}
	var page engine.PageResult[engine.Activity]
	got := call("GET", "v1/activity?q=GATE&decisions=1", "", "", false, 200)
	if json.Unmarshal([]byte(got), &page) != nil || len(page.Items) != 1 || page.Items[0].Phase != "approval" || !page.Items[0].Decision || page.Items[0].TaskID != page.Items[0].ID || strings.Contains(got, "Proceed?") {
		t.Fatal(got)
	}
	got = call("GET", "v1/activity?limit=1", "", "", false, 200)
	if json.Unmarshal([]byte(got), &page) != nil || !page.More || len(page.Items) != 1 || strings.Contains(got, "private") {
		t.Fatal(got)
	}
	const layout = `{"theme":"dark","inspectorOpen":false,"density":"compact","accent":"ocean"}`
	call("PUT", "ui/layout", layout, origin, false, 200)
	for _, bad := range []string{strings.Replace(layout, "ocean", "url(https://invalid)", 1), strings.Replace(layout, "compact", "hidden", 1), strings.Replace(layout, "}", `,"grants":[]}`, 1)} {
		call("PUT", "ui/layout", bad, origin, false, 400)
	}
	if saved := call("GET", "ui/layout", "", "", false, 200); !strings.Contains(saved, "ocean") || !strings.Contains(saved, "compact") {
		t.Fatal(saved)
	}
}

func TestSessionCheckpointSurvivesRestartAndBranch(t *testing.T) {
	root := contractHome(t)
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
		case "/v1/responses":
			calls.Add(1)
			io.WriteString(w, `{"id":"resp_1","model":"demo","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Answer"}]}]}`)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer provider.Close()
	if err := home.Atomic(root, "models.json", []byte(fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":"%s/v1","models":["demo"]}}}`, provider.URL))); err != nil {
		t.Fatal(err)
	}
	var id, binding string
	original := []string{"first", "reply", "original", "Answer"}
	for i := range 2 {
		t.Run([]string{"record", "restart"}[i], func(t *testing.T) {
			h, _ := contractHandler(t, root, "operator-code")
			request := func(path string, cmd, dest any) {
				t.Helper()
				method := "GET"
				var body io.Reader
				if cmd != nil {
					method = "POST"
					b, err := json.Marshal(cmd)
					if err != nil {
						t.Fatal(err)
					}
					body = strings.NewReader(string(b))
				}
				r := httptest.NewRequest(method, "/api/v1/"+path, body)
				r.Header.Set("Authorization", "Bearer operator-code")
				w := contractResponse(t, h, r, 200)
				if err := json.Unmarshal(w.Body.Bytes(), dest); err != nil {
					t.Fatal(err)
				}
			}
			if i == 0 {
				var accounts []model.Account
				request("models", nil, &accounts)
				binding = accounts[0].Binding
			}
			var v engine.View
			question := []string{"original", "branch"}[i]
			request("chat?summary=1", engine.ChatRequest{CommandID: question, Account: "lab", Model: "demo", Prompt: `["first","reply","` + question + `"]`}, &v)
			if i == 0 {
				id = v.ID
			} else if id == v.ID {
				t.Fatal("branch reused source run")
			}
			var result engine.View
			request("runs/"+v.ID+"/model?summary=1", engine.ModelRequest{CommandID: "send", TaskID: v.ID, Seq: v.Tasks[0].Model.Seq, Binding: binding}, &result)
			if result.Status != "completed" {
				t.Fatal(result.Tasks)
			}
			var checkpoint engine.Session
			request("sessions/"+id, nil, &checkpoint)
			if checkpoint.Binding != binding || !slices.Equal(checkpoint.Messages, original) || checkpoint.Turns != 2 {
				t.Fatalf("source changed: %+v", checkpoint)
			}
			var page engine.PageResult[engine.SessionSummary]
			request("sessions?q=FIRST&limit=1", nil, &page)
			if len(page.Items) != 1 || page.More != (i == 1) || page.Items[0].Title != question {
				t.Fatal(page)
			}
			if i == 1 {
				request("sessions?offset=1", nil, &page)
				if page.More || len(page.Items) != 1 || page.Items[0].ID != id {
					t.Fatal(page)
				}
			}
		})
	}
	if calls.Load() != 2 {
		t.Fatal("replayed provider call", calls.Load())
	}
}
