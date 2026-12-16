package main

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/plan"
)

func TestAgentReviewCLIRejectsBadInputBeforeNetwork(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()
	c := client{url: srv.URL, secret: "operator"}
	file := filepath.Join(t.TempDir(), "private-feedback-path")
	for _, args := range [][]string{
		nil,
		{"run", "child", "7", "revise"},
		{"run", "child", "7", "accept", file},
		{"run", "child", "7", "reject", file},
		{"run", "child", "7", "approve"},
		{"run", "child", "0", "accept"},
		{"run", "../child", "7", "accept"},
		{"run", "child", "7", "revise", file}, // Missing file.
	} {
		if err := c.agentReview(args, strings.NewReader("accept\n"), io.Discard); err == nil || strings.Contains(err.Error(), file) {
			t.Fatal("invalid arguments were accepted or echoed")
		}
	}
	for _, feedback := range []string{"", " \t\u2003", "private\x00note", "private\xffnote", strings.Repeat("é", agent.MaxFeedbackBytes/2+1)} {
		if err := os.WriteFile(file, []byte(feedback), 0600); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		err := c.agentReview([]string{"run", "child", "7", "revise", file}, strings.NewReader("revise\n"), &out)
		if err == nil || strings.Contains(err.Error(), "private") || out.Len() != 0 {
			t.Fatal("invalid feedback was accepted or exposed")
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid command made a network request")
	}
}

func TestAgentReviewCLIPreviewsExactTargetBeforeDispatch(t *testing.T) {
	binding := strings.Repeat("a", 64)
	const draft = `{"id":"child","state":"waiting","phase":"answer","model":{"seq":7,"account":"lab","model":"demo","agent":{"turn":2,"maxTurns":3,"draft":"Draft\n\u001b[2J\u202e"}}}`
	const proposal = `{"id":"child","state":"waiting","phase":"workspace","model":{"seq":7,"account":"lab","model":"demo","agent":{"turn":2,"maxTurns":3,"workspace":"project","proposal":{"path":"main.go","sha256":"fingerprint","old":"old\n","new":"new\u001b"}}}}`
	feedback := " note\n\x1b[2J\u202e \n"
	feedback += strings.Repeat("x", agent.MaxFeedbackBytes-len(feedback))
	file := filepath.Join(t.TempDir(), "feedback.txt")
	if err := os.WriteFile(file, []byte(feedback), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, view, decision, confirm string
		show                          []string
	}{
		{name: "accept", view: draft, decision: "accept", confirm: "accept\r\n", show: []string{`"Draft\n\x1b[2J\u202e"`, "Type accept:", "Draft accepted."}},
		{name: "reject", view: draft, decision: "reject", show: []string{`"Draft\n\x1b[2J\u202e"`, "Draft rejected."}},
		{name: "revise answer", view: draft, decision: "revise", confirm: "revise\n", show: []string{`"Draft\n\x1b[2J\u202e"`}},
		{name: "revise workspace", view: proposal, decision: "revise", confirm: "revise\n", show: []string{`Workspace: "project"`, `File: "main.go"`, `File SHA-256: "fingerprint"`, `Replace once: "old\n"`, `With: "new\x1b"`, "Unapplied workspace proposal"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			received := make(chan engine.AgentReview, 1)
			workspaceDecisions := make(chan engine.WorkspaceDecision, 2)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer operator" {
					t.Error("wrong authorization")
				}
				switch {
				case r.Method == "GET" && r.URL.Path == "/api/runs/run":
					fmt.Fprintf(w, `{"tasks":[{"id":"other","state":"waiting","phase":"answer","model":{"seq":7,"agent":{"draft":"other private draft"}}},%s]}`, tc.view)
				case r.Method == "POST" && r.URL.Path == "/api/runs/run/agent-review":
					var cmd engine.AgentReview
					if err := json.UnmarshalRead(r.Body, &cmd); err != nil {
						t.Error("invalid review JSON")
					}
					if posts.Add(1) == 1 {
						received <- cmd
					}
					fmt.Fprintf(w, `{"tasks":[{"id":"child","state":"waiting","phase":"model","model":{"seq":9,"binding":%q}}],"events":[{"output":"private journal content"}]}`, binding)
				case r.Method == "POST" && r.URL.Path == "/api/runs/run/workspace":
					var cmd engine.WorkspaceDecision
					if err := json.UnmarshalRead(r.Body, &cmd); err != nil {
						t.Error("invalid workspace decision JSON")
					}
					workspaceDecisions <- cmd
					io.WriteString(w, "{}")
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			c := client{url: srv.URL, secret: "operator"}
			args := []string{"run", "child", "7", tc.decision}
			if tc.decision == "revise" {
				args = append(args, file)
			}
			var out strings.Builder
			args[2] = "6"
			if err := c.agentReview(args, strings.NewReader(tc.confirm), &out); err == nil || posts.Load() != 0 || out.Len() != 0 {
				t.Fatal("stale sequence was previewed or dispatched")
			}
			args[2] = "7"
			if tc.view == proposal {
				for _, decision := range []string{"approve", "reject"} {
					wrongRoute := "accept"
					if decision == "reject" {
						wrongRoute = "reject"
					}
					if err := c.agentReview([]string{"run", "child", "7", wrongRoute}, strings.NewReader(wrongRoute+"\n"), &out); err == nil || !strings.Contains(err.Error(), "tuktuk workspace") || posts.Load() != 0 {
						t.Fatal("answer decision bypassed the workspace command")
					}
					if err := c.workspace([]string{"run", "child", "7", decision}, strings.NewReader(decision+"\n"), &out); err != nil {
						t.Fatal("existing workspace syntax failed", err)
					}
					select {
					case cmd := <-workspaceDecisions:
						if cmd.TaskID != "child" || cmd.Seq != 7 || cmd.Decision != decision {
							t.Fatal("workspace decision lost its target")
						}
					default:
						t.Fatal("workspace decision missing")
					}
				}
				out.Reset()
			}
			if tc.confirm != "" {
				if err := c.agentReview(args, strings.NewReader("yes\n"+tc.confirm), &out); err == nil || posts.Load() != 0 {
					t.Fatal("review dispatched without exact first-line confirmation")
				}
				out.Reset()
			}
			if err := c.agentReview(args, strings.NewReader(tc.confirm), &out); err != nil || posts.Load() != 1 {
				t.Fatal("review was not dispatched", err)
			}
			select {
			case cmd := <-received:
				if cmd.TaskID != "child" || cmd.Seq != 7 || cmd.Decision != tc.decision || !plan.ValidID(cmd.CommandID) || !strings.Contains(out.String(), cmd.CommandID) {
					t.Fatal("request was not bound to the reviewed target")
				}
				if tc.decision == "revise" && cmd.Feedback != feedback || tc.decision != "revise" && cmd.Feedback != "" {
					t.Fatal("request altered feedback bytes or attached unexpected feedback")
				}
			default:
				t.Fatal("review command missing")
			}
			wants := append(tc.show, "Run: run", "Task: child", "Sequence: 7", `Account: "lab"`, `Model: "demo"`, "Remaining model requests: 1")
			if tc.decision == "revise" {
				wants = append(wants, fmt.Sprintf("%+q", feedback), "Type revise:", "No model request was authorized.", "tuktuk model run child 9 "+binding)
			}
			for _, want := range wants {
				if !strings.Contains(out.String(), want) {
					t.Error("missing expected review preview or authorization instruction")
				}
			}
			for _, hidden := range []string{"\x1b", "\u202e", "other private draft", "private journal content"} {
				if strings.Contains(out.String(), hidden) {
					t.Error("output exposed terminal controls, unrelated draft, or journal")
				}
			}
		})
	}
}
