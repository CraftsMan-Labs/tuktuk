package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/server"
)

func TestDecideUsesActiveApproval(t *testing.T) {
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	const legacyID = "00000000000000000000000000000000"
	legacy, err := os.ReadFile("../../internal/engine/testdata/approve.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	// Keep only through the original approval request, with the old hashes intact.
	legacy = bytes.Join(bytes.SplitN(legacy, []byte("\n"), 4)[:3], []byte("\n"))
	legacy = append(legacy, '\n')
	for _, dir := range []string{"runs/" + legacyID, "workflows"} {
		if err := home.Dir(root, dir); err != nil {
			t.Fatal(err)
		}
	}
	legacyPath := "runs/" + legacyID + "/events.jsonl"
	if err := home.Atomic(root, legacyPath, legacy); err != nil {
		t.Fatal(err)
	}
	const twoApprovals = `{"version":1,"id":"review","start":"first","steps":[{"id":"first","type":"approval","prompt":"First?","onApprove":"second"},{"id":"second","type":"approval","prompt":"Second?","onApprove":"end"},{"id":"end","type":"end"}]}`
	if err := home.Atomic(root, "workflows/review.json", []byte(twoApprovals)); err != nil {
		t.Fatal(err)
	}
	c := startCLI(t, root)
	view := func(method, path, request string) engine.View {
		t.Helper()
		data, err := c.call(method, path, []byte(request))
		if err != nil {
			t.Fatal(err)
		}
		var v engine.View
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	decide := func(id, seq, decision string) {
		t.Helper()
		if err := clientCommand(root, []string{"decide", id, seq, decision}); err != nil {
			t.Fatal(err)
		}
	}
	decide(legacyID, "3", "approve")
	if v := view("GET", "runs/"+legacyID, ""); v.Status != "completed" || v.Approval != nil {
		t.Fatalf("legacy decision: %+v", v)
	}
	if got, err := home.Read(root, legacyPath, 32<<10); err != nil || !bytes.HasPrefix(got, legacy) {
		t.Fatalf("legacy prefix changed: %v", err)
	}

	v := view("POST", "runs", `{"planId":"review","commandId":"two-approvals","input":{}}`)
	decide(v.ID, "2", "approve")
	if err := clientCommand(root, []string{"decide", v.ID, "2", "reject"}); err == nil || err.Error() != "not the active approval request" {
		t.Fatalf("stale approval: %v", err)
	}
	decide(v.ID, "4", "reject")
	if v := view("GET", "runs/"+v.ID, ""); v.Status != "rejected" || v.Approval != nil {
		t.Fatalf("second decision: %+v", v)
	}
}

func TestRunCLIReportsCommandID(t *testing.T) {
	if args := flag.Args(); len(args) > 0 && args[0] == "run" {
		if err := run(args); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	requests := make(chan engine.Start, 1)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var start engine.Start
		if r.Method != http.MethodPost || r.URL.Path != "/api/runs" || json.UnmarshalRead(r.Body, &start) != nil {
			http.Error(w, "invalid start request", http.StatusBadRequest)
			return
		}
		requests <- start
		// The client cannot tell whether the request committed before this error.
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer endpoint.Close()
	dir := t.TempDir()
	state := dir + "/state"
	root, err := home.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for name, value := range map[string]string{"address": strings.TrimPrefix(endpoint.URL, "http://"), "secret": home.Token(32)} {
		if err := home.Atomic(root, name, []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	input := dir + "/input.json"
	if err := os.WriteFile(input, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunCLIReportsCommandID$", "--", "run", "example", input)
	cmd.Env = append(os.Environ(), "TUKTUK_HOME="+state)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	line, status, ok := strings.Cut(stderr.String(), "\n")
	id, prefixOK := strings.CutPrefix(line, "Command ID: ")
	if err == nil || len(out) != 0 || !ok || !prefixOK || len(id) != 32 || status != "503 Service Unavailable\n" {
		t.Fatalf("ambiguous start: stdout=%q, stderr=%q, err=%v", out, stderr.String(), err)
	}
	select {
	case start := <-requests:
		if start.CommandID != id {
			t.Fatalf("reported command ID %q did not match the submitted ID %q", id, start.CommandID)
		}
	default:
		t.Fatal("did not receive the start request")
	}
}

func TestSignalCLI(t *testing.T) {
	if args := flag.Args(); len(args) > 0 && args[0] == "signal" {
		if err := run(args); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	dir := t.TempDir()
	state := dir + "/state"
	root, err := home.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	c := startCLI(t, root)
	const workflow = `{"version":1,"id":"wait","start":"hold","steps":[{"id":"hold","type":"signal","signal":"release","key":"job","onSignal":"end"},{"id":"end","type":"end"}]}`
	if err := home.Atomic(root, "workflows/wait.json", []byte(workflow)); err != nil {
		t.Fatal(err)
	}
	started, err := c.call("POST", "runs", []byte(`{"planId":"wait","commandId":"start","input":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	var v engine.View
	if err := json.Unmarshal(started, &v); err != nil || v.Task.State != "sleeping" {
		t.Fatalf("waiting run: %s, %v", started, err)
	}
	const marker = "cli-private-synthetic-value"
	value := `{"data":"` + marker + strings.Repeat("x", (64<<10)-len(`{"data":""}`)-len(marker)) + `"}`
	invoke := func(raw string) ([]byte, string, error) {
		t.Helper()
		path := dir + "/value.json"
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSignalCLI$", "--", "signal", v.ID, "release", "job", path)
		cmd.Env = append(os.Environ(), "TUKTUK_HOME="+state)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		return out, stderr.String(), err
	}
	if out, stderr, err := invoke(value + " "); err == nil || len(out) != 0 || stderr != "file exceeds 65536 bytes\n" {
		t.Fatalf("oversized file: stdout=%q, stderr=%q, err=%v", out, stderr, err)
	}
	if out, stderr, err := invoke(`[]`); err == nil || len(out) != 0 || stderr != "signal value must be a JSON object\n" {
		t.Fatalf("non-object value: stdout=%q, stderr=%q, err=%v", out, stderr, err)
	}
	out, stderr, err := invoke(value)
	if err != nil {
		t.Fatalf("signal: %v: %s", err, stderr)
	}
	id, ok := strings.CutPrefix(strings.TrimSuffix(stderr, "\n"), "Command ID: ")
	if !ok || len(id) != 32 || !bytes.Contains(out, []byte(`"commandId":"`+id+`"`)) {
		t.Fatalf("command ID did not match the receipt: %q", stderr)
	}
	if bytes.Contains(out, []byte(marker)) || strings.Contains(stderr, marker) {
		t.Fatal("signal value leaked to CLI output")
	}
	var result struct {
		Result string      `json:"result"`
		Run    engine.View `json:"run"`
	}
	if err := json.Unmarshal(out, &result); err != nil || result.Result != "delivered" || result.Run.Status != "completed" {
		t.Fatalf("invalid stdout response: %s, %v", out, err)
	}
	out, stderr, err = invoke(`{}`)
	line, status, ok := strings.Cut(stderr, "\n")
	retryID, prefixOK := strings.CutPrefix(line, "Command ID: ")
	if err == nil || len(out) != 0 || !ok || !prefixOK || len(retryID) != 32 || retryID == id || status != "409 Conflict\n" {
		t.Fatalf("conflicting delivery: stdout=%q, stderr=%q, err=%v", out, stderr, err)
	}
}

func TestParallelCLI(t *testing.T) {
	dir := t.TempDir()
	root, err := home.Open(dir + "/state")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	c := startCLI(t, root)
	const workflow = `{"version":1,"id":"fork","start":"split","steps":[{"id":"split","type":"parallel","children":["review","wait"],"join":"allSettled","next":"end"},{"id":"review","type":"approval","prompt":"Proceed?","onApprove":"approved"},{"id":"approved","type":"end"},{"id":"wait","type":"signal","signal":"release","key":"job","onSignal":"released"},{"id":"released","type":"end"},{"id":"end","type":"end"}]}`
	if err := home.Atomic(root, "workflows/fork.json", []byte(workflow)); err != nil {
		t.Fatal(err)
	}
	view := func(method, path, request string) engine.View {
		t.Helper()
		data, err := c.call(method, path, []byte(request))
		if err != nil {
			t.Fatal(err)
		}
		var v engine.View
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	invoke := func(args ...string) {
		t.Helper()
		if err := clientCommand(root, args); err != nil {
			t.Fatal(err)
		}
	}
	start := func(command string) engine.View {
		t.Helper()
		return view("POST", "runs", fmt.Sprintf(`{"planId":"fork","commandId":%q,"input":{}}`, command))
	}
	run := start("decide-and-signal")
	if len(run.Tasks) != 3 || run.Approval != nil || run.Tasks[1].Approval == nil {
		t.Fatalf("expected a child approval: %+v", run)
	}
	invoke("decide", run.ID, fmt.Sprint(run.Tasks[1].Approval.ApprovalSeq), "approve")
	path := dir + "/value.json"
	if err := os.WriteFile(path, []byte(`{"test":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	invoke("signal", run.ID, "release", "job", path, "c-wait")
	if v := view("GET", "runs/"+run.ID, ""); v.Status != "completed" {
		t.Fatalf("child decision and delivery did not finish run: %+v", v)
	}

	run = start("cancel-child-and-root")
	invoke("cancel", run.ID, "c-wait")
	if v := view("GET", "runs/"+run.ID, ""); v.Status != "pending" || len(v.Tasks) != 3 ||
		v.Tasks[1].Approval == nil || v.Tasks[2].State != "cancelled" {
		t.Fatalf("expected only the selected child to be cancelled: %+v", v)
	}
	invoke("cancel", run.ID)
	if v := view("GET", "runs/"+run.ID, ""); v.Status != "cancelled" || len(v.Tasks) != 3 ||
		v.Tasks[0].State != "cancelled" || v.Tasks[1].State != "cancelled" {
		t.Fatalf("expected root and its remaining child to be cancelled: %+v", v)
	}
}

func startCLI(t *testing.T, root *os.Root) client {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, root) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	ready, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		address, err := home.Read(root, "address", 64)
		if err == nil {
			secret, err := home.Read(root, "secret", 64)
			if err != nil {
				t.Fatal(err)
			}
			return client{url: "http://" + string(address), secret: string(secret)}
		}
		select {
		case <-ready.Done():
			t.Fatalf("server address unavailable: %v", err)
		case <-ticker.C:
		}
	}
}
