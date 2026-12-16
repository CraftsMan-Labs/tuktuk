package main

import (
	"context"
	"encoding/json/v2"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
)

func TestReviewCLI(t *testing.T) {
	if args := flag.Args(); len(args) > 0 && args[0] == "inspect-review" {
		if err := run(args); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	var writes atomic.Int32
	objects := make(chan string, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		writes.Add(1)
		select {
		case objects <- string(b):
		default:
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	dir := t.TempDir()
	state := dir + "/state"
	root, err := home.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	if err := home.Dir(root, "workflows"); err != nil {
		t.Fatal(err)
	}
	const workflow = `{"version":1,"id":"notify","start":"split","steps":[{"id":"split","type":"parallel","children":["send","other"],"join":"allSettled","next":"end"},{"id":"send","type":"effect","action":"notify","body":{"case":42},"next":"sent"},{"id":"sent","type":"end"},{"id":"other","type":"end"},{"id":"end","type":"end"}]}`
	if err := home.Atomic(root, "workflows/notify.json", []byte(workflow)); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`{"notify":{"url":%q,"strategy":"manual","gate":{"version":"v1","allowEdit":true,"hooks":[{"type":"set","field":"queue","value":"support"},{"type":"review"}]}}}`, receiver.URL+"/notify")
	if err := home.Atomic(root, "effects.json", []byte(config)); err != nil {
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
	const taskID = "c-send"
	review := func(v engine.View) *engine.Review {
		t.Helper()
		for _, task := range v.Tasks {
			if task.ID == taskID && task.Review != nil {
				return task.Review
			}
		}
		t.Fatalf("no child review in %+v", v.Tasks)
		return nil
	}
	started := view("POST", "runs", `{"planId":"notify","commandId":"start","input":{}}`)
	path := "runs/" + started.ID
	initial := review(started)
	oldSeq := strconv.Itoa(initial.ApprovalSeq)
	invoke := func(task, seq string, args ...string) error {
		return clientCommand(root, append([]string{"review", started.ID, task, seq}, args...))
	}
	file := dir + "/edit.json"
	if err := invoke(taskID, oldSeq, "edit"); err == nil || err.Error() != usage {
		t.Fatalf("edit requires a file: %v", err)
	}
	if err := invoke(taskID, oldSeq, "approve", file); err == nil || err.Error() != usage {
		t.Fatalf("approval must not take a file: %v", err)
	}
	if err := invoke(started.ID, oldSeq, "approve"); err == nil || err.Error() != "no active review for this task" {
		t.Fatalf("child sequence must not select a review on the wrong task: %v", err)
	}
	if err := os.WriteFile(file, []byte(`{"case":1,"case":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := invoke(taskID, oldSeq, "edit", file); err == nil || err.Error() != "review body must be a JSON object" {
		t.Fatalf("duplicate JSON field: %v", err)
	}
	const large = "9007199254740993123456789"
	if err := os.WriteFile(file, []byte(`{"queue":"override","case":`+large+`}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := invoke(taskID, oldSeq, "edit", file); err != nil {
		t.Fatal(err)
	}
	edited := review(view("GET", path, ""))
	if edited.ApprovalSeq <= initial.ApprovalSeq || !strings.Contains(edited.Body, `"case":`+large) || !strings.Contains(edited.Body, `"queue":"support"`) {
		t.Fatalf("unexpected edited evidence: %+v", edited)
	}
	if err := invoke(taskID, oldSeq, "approve"); err == nil || err.Error() != "not the active review sequence" || writes.Load() != 0 {
		t.Fatalf("stale CLI approval: %v, writes=%d", err, writes.Load())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestReviewCLI$", "--", "inspect-review", started.ID, taskID)
	cmd.Env = append(os.Environ(), "TUKTUK_HOME="+state)
	out, err := cmd.CombinedOutput()
	seq := strconv.Itoa(edited.ApprovalSeq)
	if evidence := string(out); err != nil || !strings.Contains(evidence, "Approval sequence: "+seq+"\n") ||
		!strings.Contains(evidence, "Policy digest: "+edited.PolicyDigest+"\n") || !strings.HasSuffix(evidence, "\nBody:\n"+edited.Body+"\n") {
		t.Fatalf("unexpected inspection: %s, %v", out, err)
	}
	if err := invoke(taskID, seq, "approve"); err != nil {
		t.Fatal(err)
	}
	if finished := view("GET", path, ""); finished.Status != "completed" || writes.Load() != 1 {
		t.Fatalf("approval should deliver once and complete: status=%s, writes=%d", finished.Status, writes.Load())
	}
	select {
	case got := <-objects:
		if got != edited.Body {
			t.Fatalf("got %q, want exactly %q", got, edited.Body)
		}
	default:
		t.Fatal("approved request did not reach receiver")
	}
}
