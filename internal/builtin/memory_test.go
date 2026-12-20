package builtin

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"tuktuk/internal/home"
)

func memoryTestHome(t *testing.T) Host {
	t.Helper()
	root, err := home.Open(t.TempDir() + "/home")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return Host{Root: root}
}

func memoryTestPolicy(t *testing.T, host Host, policy string) {
	t.Helper()
	if err := home.Atomic(host.Root, memoryConfig, []byte(policy)); err != nil {
		t.Fatal(err)
	}
}

func memoryTestPage(t *testing.T, host Host, req Request) Page {
	t.Helper()
	page, err := memoryPlugin.Open(context.Background(), host, req)
	if err != nil {
		t.Fatalf("%s: %v", req.Op, err)
	}
	return page
}

func memoryTestAction(t *testing.T, page Page, op, input string) Request {
	t.Helper()
	for _, action := range page.Actions {
		if action.Op != op {
			continue
		}
		if (op == "create" || op == "replace" || op == "delete") && action.Confirm == "" {
			t.Fatalf("%s did not ask for confirmation", op)
		}
		if (op == "create" || op == "replace") && action.Prompt == "" {
			t.Fatalf("%s did not ask for text", op)
		}
		return Request{Op: op, Key: action.Key, Input: input}
	}
	t.Fatalf("missing %s action: %+v", op, page.Actions)
	return Request{}
}

func TestMemoryPersistenceAndScopeChanges(t *testing.T) {
	host := memoryTestHome(t)
	setup := memoryTestPage(t, host, Request{Op: "open"})
	if len(setup.Actions) != 0 || !strings.Contains(setup.Text, `{"personal":"write","reference":"read"}`) {
		t.Fatalf("missing setup instructions: %+v", setup)
	}
	memoryTestPolicy(t, host, `{"personal":"write","reference":"read"}`)
	const note = "Runbook\nDeploy only after checking backups."
	list := Request{Op: "list", Key: "personal"}
	create := memoryTestAction(t, memoryTestPage(t, host, list), "create", note)
	written := memoryTestPage(t, host, create)
	if written.Context != "" {
		t.Fatal("creating a note exposed draft context")
	}
	if _, err := memoryPlugin.Open(context.Background(), host, create); !errors.Is(err, memoryStale) {
		t.Fatalf("replayed create: %v", err)
	}
	info, err := host.Root.Stat("memory-notes-personal.json")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode() != 0600 {
		t.Fatalf("note storage mode: %v", info.Mode())
	}
	read := memoryTestAction(t, memoryTestPage(t, host, list), "read", "")
	search := Request{Op: "search", Key: "personal", Input: "BACKUPS"}
	if found := memoryTestAction(t, memoryTestPage(t, host, search), "read", ""); found != read {
		t.Fatal("body search returned a different note")
	}
	search.Key = "reference"
	if page := memoryTestPage(t, host, search); !strings.Contains(page.Text, "No matching notes") {
		t.Fatal("search crossed a scope boundary")
	}
	create = memoryTestAction(t, memoryTestPage(t, host, list), "create", "New note")
	replace := memoryTestAction(t, written, "replace", "Replacement")
	remove := memoryTestAction(t, written, "delete", "")
	draft := memoryTestAction(t, written, "draft", "")

	root, err := home.Open(host.Root.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	host = Host{Root: root}
	memoryTestPolicy(t, host, `{"personal":"read","reference":"read"}`)
	for _, req := range []Request{create, replace, remove} {
		if _, err := memoryPlugin.Open(context.Background(), host, req); err == nil || err.Error() != "memory scope is read-only" {
			t.Fatalf("%s inherited a downgraded grant: %v", req.Op, err)
		}
	}
	view := memoryTestPage(t, host, read)
	if !strings.Contains(view.Text, note) || view.Context != "" || len(view.Actions) != 1 || view.Actions[0].Op != "draft" {
		t.Fatalf("unexpected read-only note: %+v", view)
	}
	if prepared := memoryTestPage(t, host, draft); prepared.Context != note {
		t.Fatalf("draft content = %q", prepared.Context)
	}
	if reference := memoryTestPage(t, host, Request{Op: "list", Key: "reference"}); len(reference.Actions) != 0 || strings.Contains(reference.Text, "Runbook") {
		t.Fatalf("note leaked to other scope: %+v", reference)
	}
	wrongScope := read
	wrongScope.Key = "reference:" + strings.SplitN(read.Key, ":", 2)[1]
	if p, err := memoryPlugin.Open(context.Background(), host, wrongScope); err == nil || p.Text != "" || p.Context != "" {
		t.Fatalf("wrong scope exposed note: %+v, %v", p, err)
	}

	memoryTestPolicy(t, host, `{"reference":"read"}`)
	for _, req := range []Request{list, read, draft, create, replace, remove} {
		if p, err := memoryPlugin.Open(context.Background(), host, req); err == nil || p.Text != "" || p.Context != "" || len(p.Actions) != 0 {
			t.Fatalf("revoked %s exposed memory: %+v, %v", req.Op, p, err)
		}
	}
	memoryTestPolicy(t, host, `{"personal":"write"}`)
	current := memoryTestPage(t, host, read)
	if !strings.Contains(current.Text, note) {
		t.Fatalf("revocation removed existing notes: %q", current.Text)
	}
	deleted := memoryTestPage(t, host, remove)
	if strings.Contains(deleted.Text, "Runbook") || len(deleted.Actions) != 1 || deleted.Actions[0].Op != "create" {
		t.Fatalf("deleted note remains in scope: %+v", deleted)
	}
	if _, err := memoryPlugin.Open(context.Background(), host, read); !errors.Is(err, memoryStale) {
		t.Fatalf("deleted note remained readable: %v", err)
	}
	if _, err := memoryPlugin.Open(context.Background(), host, create); !errors.Is(err, memoryStale) {
		t.Fatalf("delete reset the scope revision: %v", err)
	}
}

func TestMemoryConcurrentReplacementRejectsStaleActions(t *testing.T) {
	host := memoryTestHome(t)
	memoryTestPolicy(t, host, `{"personal":"write"}`)
	list := Request{Op: "list", Key: "personal"}
	created := memoryTestPage(t, host, memoryTestAction(t, memoryTestPage(t, host, list), "create", "Original"))
	replace := memoryTestAction(t, created, "replace", "")
	remove := memoryTestAction(t, created, "delete", "")
	draft := memoryTestAction(t, created, "draft", "")
	read := memoryTestAction(t, memoryTestPage(t, host, list), "read", "")

	type result struct {
		text string
		err  error
	}
	start, done := make(chan struct{}), make(chan result, 2)
	for _, text := range []string{"First replacement", "Second replacement"} {
		go func() {
			<-start
			req := replace
			req.Input = text
			_, err := memoryPlugin.Open(context.Background(), host, req)
			done <- result{text, err}
		}()
	}
	close(start)
	first, second := <-done, <-done
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || !errors.Is(second.err, memoryStale) {
		t.Fatalf("expected one successful replacement and one stale request, got %v, %v", first.err, second.err)
	}
	for _, req := range []Request{remove, draft} {
		if _, err := memoryPlugin.Open(context.Background(), host, req); !errors.Is(err, memoryStale) {
			t.Fatalf("old %s action accepted after replacement: %v", req.Op, err)
		}
	}
	current := memoryTestPage(t, host, read)
	prepared := memoryTestPage(t, host, memoryTestAction(t, current, "draft", ""))
	if prepared.Context != first.text {
		t.Fatalf("winning text was not persisted: got %q, want %q", prepared.Context, first.text)
	}
}

func TestMemoryRejectsInvalidPolicyAndUnsafeNotes(t *testing.T) {
	host := memoryTestHome(t)
	open := Request{Op: "open"}
	for _, policy := range []string{`null`, `{"personal":"admin"}`, `{"../personal":"write"}`, `{"personal":"read","personal":"write"}`} {
		memoryTestPolicy(t, host, policy)
		if _, err := memoryPlugin.Open(context.Background(), host, open); err == nil {
			t.Fatalf("accepted invalid policy %s", policy)
		}
	}
	memoryTestPolicy(t, host, `{"personal":"write"}`)
	if err := host.Root.Chmod(memoryConfig, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := memoryPlugin.Open(context.Background(), host, open); err == nil {
		t.Fatal("accepted non-private policy")
	}
	memoryTestPolicy(t, host, `{"personal":"write"}`)
	list := Request{Op: "list", Key: "personal"}
	create := memoryTestAction(t, memoryTestPage(t, host, list), "create", "")
	for _, text := range []string{"\t\n", "escape\x1b[31m", "invalid\xff", strings.Repeat("x", (16<<10)+1)} {
		create.Input = text
		if _, err := memoryPlugin.Open(context.Background(), host, create); err == nil {
			t.Fatal("accepted invalid note input")
		}
	}
	create.Input = strings.Repeat("猫", 60) + "\r\nMultiline text"
	written := memoryTestPage(t, host, create)
	if strings.Contains(written.Text, "\r") {
		t.Fatalf("note contains a carriage return: %q", written.Text)
	}
	label := memoryTestPage(t, host, list).Actions[0].Label
	if !utf8.ValidString(label) || len(label) > 240 || strings.Contains(label, "Multiline text") {
		t.Fatalf("invalid display label %q", label)
	}
	if err := host.Root.Rename("memory-notes-personal.json", "moved.json"); err != nil {
		t.Fatal(err)
	}
	if err := host.Root.Symlink("moved.json", "memory-notes-personal.json"); err != nil {
		t.Fatal(err)
	}
	if p, err := memoryPlugin.Open(context.Background(), host, list); err == nil || len(p.Actions) != 0 {
		t.Fatalf("followed symlink to notes: %+v, %v", p, err)
	}
}
