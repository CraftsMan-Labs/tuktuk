package builtin

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOMTRuntimeRejectsUnconfiguredOrPublicImage(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	host := Host{Root: root}
	terminalPlugin.SetEnabled(host, true)
	defer terminalPlugin.SetEnabled(host, false)

	checkLocked := func(want string) {
		t.Helper()
		page, err := terminalPlugin.Open(t.Context(), host, Request{Op: "open"})
		if err != nil || !strings.Contains(page.Text, want) {
			t.Fatalf("expected locked page %q, got %q (%v)", want, page.Text, err)
		}
		if slices.ContainsFunc(page.Actions, func(a Action) bool { return a.Op == "prepare-shell" }) {
			t.Fatal("unconfigured terminal offered a launch")
		}
		if _, err := terminalPlugin.Open(t.Context(), host, Request{Op: "prepare-shell"}); err == nil {
			t.Fatal("unconfigured terminal accepted a direct launch review")
		}
	}
	checkLocked("owner-only " + omtRuntimeFile)
	path := filepath.Join(dir, omtRuntimeFile)
	if err := os.WriteFile(path, []byte(`{"terminal_image":"sha256:`+strings.Repeat("a", 64)+`"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	checkLocked("owner-only " + omtRuntimeFile)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"terminal_image":"toolbox:latest"}`), 0600); err != nil {
		t.Fatal(err)
	}
	checkLocked("full local sha256: image ID")
}

func TestOMTRuntimeInputReviewPinsScopeImageAndRevision(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	image := "sha256:" + strings.Repeat("a", 64)
	job := &omtRuntimeJob{id: "interactive-job", image: image, kind: "shell", scope: omtTerminal,
		cancel: cancel, input: make(chan string, 1)}
	state := &omtRuntimeState{jobs: map[string]*omtRuntimeJob{job.id: job}, approvals: make(map[string]*omtRuntimeApproval)}

	prepare := func(op, input string) Action {
		t.Helper()
		page, err := state.run(nil, omtTerminal, Request{Op: op, Key: job.id, Input: input}, image, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, action := range page.Actions {
			if action.Op == "apply" && action.Confirm != "" && action.Key != "" {
				return action
			}
		}
		t.Fatalf("no explicit confirmation on %q review", op)
		return Action{}
	}
	apply := func(scope omtRuntimeScope, action Action, image string) error {
		_, err := state.run(nil, scope, Request{Op: action.Op, Key: action.Key}, image, nil)
		return err
	}
	input := prepare("prepare-input", "echo first")
	stale := prepare("prepare-stop", "")
	if err := apply(omtEval, input, image); err == nil {
		t.Fatal("eval accepted the terminal's review")
	}
	if err := apply(omtTerminal, input, image+"changed"); err == nil {
		t.Fatal("approval remained valid after the configured image changed")
	}
	select {
	case value := <-job.input:
		t.Fatalf("unapproved input was sent: %q", value)
	default:
	}
	if err := apply(omtTerminal, input, image); err != nil {
		t.Fatal(err)
	}
	select {
	case value := <-job.input:
		if value != "echo first\n" {
			t.Fatalf("wrong input: %q", value)
		}
	default:
		t.Fatal("accepted input was not sent")
	}
	if err := apply(omtTerminal, input, image); err != nil {
		t.Fatalf("replay did not return the disposition: %v", err)
	}
	select {
	case value := <-job.input:
		t.Fatalf("approval replay sent input again: %q", value)
	default:
	}
	if err := apply(omtTerminal, stale, image); err == nil || ctx.Err() != nil {
		t.Fatal("concurrent stale stop changed the newer job revision")
	}
	stop := prepare("prepare-stop", "")
	_, err := state.run(nil, omtTerminal, Request{Op: stop.Op, Key: stop.Key}, "", os.ErrNotExist)
	if err != nil || ctx.Err() == nil {
		t.Fatalf("fresh stop not accepted after removing config: %v", err)
	}
}

func TestOMTRuntimeArgvSeparatesSandboxFlags(t *testing.T) {
	for _, input := range []string{`"echo"`, `["--privileged"]`, `["echo",null]`, `["echo","\u0000"]`, `[]`, `null`} {
		if argv, err := omtRuntimeParseArgv(input); err == nil {
			t.Errorf("accepted invalid argv %q as %q", input, argv)
		}
	}
	argv, err := omtRuntimeParseArgv(`["printf","--network=host","$(hostname)",""]`)
	if err != nil {
		t.Fatal(err)
	}
	job := &omtRuntimeJob{id: "test-job", image: "sha256:" + strings.Repeat("a", 64), kind: "job"}
	args := omtRuntimePodmanArgs(job, argv)
	image := slices.Index(args, job.image)
	if image < 0 || !slices.Equal(args[image+1:], []string{"printf", "--network=host", "$(hostname)", ""}) || !slices.Contains(args[:image], "--network=none") {
		t.Fatalf("user arguments not isolated behind the image boundary: %q", args)
	}
}

func TestOMTRuntimeOutputRendersBoundedPlainText(t *testing.T) {
	var out omtRuntimeOutput
	prefix := strings.Repeat("a", omtRuntimeMaxLog)
	suffix := "\r\n\x1b]52;c;opaque\a\u202Estatus"
	out.Write([]byte(prefix))
	if data, truncated := out.snapshot(); truncated || data != prefix {
		t.Fatal("dropped output at the exact buffer boundary")
	}
	out.Write([]byte(suffix))
	snapshot, truncated := out.snapshot()
	if !truncated || snapshot != prefix[len(suffix):]+suffix {
		t.Fatal("log snapshot lost or reordered the recent output after wrapping")
	}
	if got := omtRuntimeDisplay(snapshot); strings.ContainsAny(got, "\r\x1b\a\u202E") || !strings.HasSuffix(got, "status") {
		t.Fatal("sandbox controls reached the client output")
	}
}
