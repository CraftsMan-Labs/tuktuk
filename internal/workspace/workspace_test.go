package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func TestWorkspaceGrantAndInputBounds(t *testing.T) {
	g := Grant{ID: strings.Repeat("a", 64), Files: []string{"x/" + strings.Repeat("a", 254)}, Tools: []string{readFile, editFile}}
	if !g.Valid() || !g.Allows([]string{"calculate", readFile, "text_stats"}) || g.Allows([]string{search}) || g.Allows([]string{"shell"}) {
		t.Fatal("grant did not enforce the expected workspace permission set")
	}
	badGrants := []Grant{
		{ID: g.ID + "a", Files: g.Files, Tools: g.Tools},
		{ID: g.ID, Files: []string{"a", "a"}, Tools: g.Tools},
		{ID: g.ID, Files: g.Files, Tools: []string{readFile, readFile}},
		{ID: g.ID, Files: g.Files, Tools: []string{"calculate"}},
		{ID: g.ID, Files: g.Files, Tools: []string{runCheck}},
		{ID: g.ID, Files: g.Files, Tools: g.Tools, Check: &Check{}},
	}
	for _, grant := range badGrants {
		if grant.Valid() {
			t.Errorf("accepted invalid grant: %+v", grant)
		}
	}
	for _, path := range []string{"", ".", ".file", "/a.go", "a/", "a//b", "a/../b", "a/./b", "a/.hidden/b", "a\\b", "a:b", "é.go", g.Files[0] + "a"} {
		if ValidInput(readFile, path) || (Grant{ID: g.ID, Files: []string{path}, Tools: g.Tools}).Valid() {
			t.Errorf("accepted unsafe path %q", path)
		}
	}
	if !ValidInput(search, strings.Repeat("é", 256)) || ValidInput(search, strings.Repeat("é", 257)) || ValidInput(search, "\x00") || ValidInput(search, "\xff") || ValidInput(search, "") {
		t.Error("search did not enforce byte, encoding, and text limits")
	}
	for _, input := range []string{
		`null`, `[]`, `{"path":"a","old":"x"}`, `{"Path":"a","old":"x","new":"y"}`,
		`{"path":"a","old":"x","new":"y","extra":0}`, `{"path":"a","old":"x","new":"y","\u006f ld":"x"}`,
		`{"path":"a","old":"x","\u006fld":"y","new":"z"}`, `{"path":"a","old":"x","new":null}`,
		`{"path":"a","old":"","new":"y"}`, `{"path":"a","old":"x","new":"x"}`,
		`{"path":"a","old":"x","new":"\u0000"}`, `{"path":"a","old":"x","new":"\ud800"}`,
		`{"path":"a","old":"x","new":"y"} true`, strings.Repeat(" ", maxInputBytes) + `{"path":"a","old":"x","new":"y"}`,
	} {
		if ValidInput(editFile, input) {
			t.Errorf("accepted malformed edit input %q", input)
		}
	}
	if path, old, replacement, ok := EditFields(`{"path":"sub/a.go","old":"x\n","new":""}`); !ok || path != "sub/a.go" || old != "x\n" || replacement != "" {
		t.Fatalf("valid deletion did not decode: %q %q %q %v", path, old, replacement, ok)
	}
}

func openWorkspaceTest(t *testing.T) (string, *os.Root) {
	t.Helper()
	home := t.TempDir()
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(home, "workspaces", "stage")
	for _, dir := range []string{filepath.Dir(base), base} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return base, root
}

func writeWorkspaceTest(t *testing.T, base, path, text string, mode os.FileMode) {
	t.Helper()
	target := filepath.Join(base, path)
	if err := os.WriteFile(target, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, mode); err != nil {
		t.Fatal(err)
	}
}

func TestFindUsesOnlyExplicitStagePaths(t *testing.T) {
	base, root := openWorkspaceTest(t)
	for _, dir := range []string{"src", "src/deep", "outside", "outside/deep"} {
		target := filepath.Join(base, dir)
		if err := os.Mkdir(target, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(target, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"root.go", "src/a.go", "src/deep/b.go", "src/deep/c.txt", "src/ungranted.go", "outside/deep/secret.go"} {
		writeWorkspaceTest(t, base, file, "not part of discovery output", 0600)
	}
	g := Grant{ID: "stage", Files: []string{"src/deep/c.txt", "src/deep/b.go", "src/a.go", "root.go"}, Tools: []string{find, readFile}}
	for _, tt := range []struct{ pattern, want string }{
		{"*.go", "root.go\nsrc/a.go\nsrc/deep/b.go"},
		{"**/*.go", "root.go\nsrc/a.go\nsrc/deep/b.go"},
		{"src/*.go", "src/a.go"},
		{"src/**/[ab].go", "src/a.go\nsrc/deep/b.go"},
		{"**/deep/**/b.g?", "src/deep/b.go"},
		{"src/**", "src/a.go\nsrc/deep/b.go\nsrc/deep/c.txt"},
		{"**/", "src/\nsrc/deep/"},
		{"src/**/", "src/\nsrc/deep/"},
		{"deep/", "src/deep/"},
		{"outside/**", noMatches},
		{"ungranted.go", noMatches},
		{"src", noMatches},
	} {
		got, p, err := Prepare(t.Context(), root, g, find, tt.pattern)
		if err != nil || p != nil || got != tt.want {
			t.Errorf("find %q: %q, %+v, %v; want %q", tt.pattern, got, p, err, tt.want)
		}
		if !ValidReadResult(find, tt.pattern, got) || !g.AllowsFindResult(got) {
			t.Errorf("valid discovery result did not survive replay or live recheck: %q", got)
		}
	}
	if !g.Allows([]string{"calculate", "find_path", find, readFile}) || IsTool("find_path") {
		t.Fatal("operator Find is not independent of staged-workspace permission")
	}
	if _, _, err := Prepare(t.Context(), root, g, readFile, "src/ungranted.go"); !errors.Is(err, errNotGranted) {
		t.Fatalf("finding a directory widened its read authority: %v", err)
	}
	g.Tools = []string{readFile}
	if _, _, err := Prepare(t.Context(), root, g, find, "*"); !errors.Is(err, errNotGranted) {
		t.Fatalf("read_file implicitly granted discovery: %v", err)
	}
	g.Tools = []string{"find_path"}
	if g.Valid() {
		t.Fatal("accepted an operator-only Find as a workspace grant")
	}
}

func TestFindRejectsUnsafeMatches(t *testing.T) {
	base, root := openWorkspaceTest(t)
	outside := t.TempDir()
	writeWorkspaceTest(t, outside, "other.go", "private", 0600)
	writeWorkspaceTest(t, base, "regular.go", "staged", 0600)
	if err := os.Symlink(outside, filepath.Join(base, "dirlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("regular.go", filepath.Join(base, "symlink.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(base, "regular.go"), filepath.Join(base, "hardlink.go")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(base, "fifo.go"), 0600); err != nil {
		t.Fatal(err)
	}
	g := Grant{ID: "stage", Files: []string{"dirlink/other.go", "symlink.go", "hardlink.go", "fifo.go"}, Tools: []string{find}}
	for _, pattern := range []string{"**/", "dirlink/**", "symlink.go", "hardlink.go", "fifo.go"} {
		if result, _, err := Prepare(t.Context(), root, g, find, pattern); result != "" || !errors.Is(err, errStageFile) {
			t.Errorf("find exposed an unsafe match for %q: %q, %v", pattern, result, err)
		}
	}
}

func TestFindValidationAndBounds(t *testing.T) {
	for _, pattern := range []string{"", "/", "/**", "../*.go", "src/../*", "src/./*", "x//y", "x//", `C:\x`, "x\n*", "é", "[abc", strings.Repeat("*", maxInputBytes+1)} {
		if ValidInput(find, pattern) {
			t.Errorf("accepted invalid glob %q", pattern)
		}
	}
	for _, result := range []string{"", "/a.go", "a.go\n../b.go", "a.go\na.go", "b.go\na.go", "a.go\nz.txt", "a.go/", "a.go\n", "a.go" + truncated} {
		if ValidReadResult(find, "*.go", result) {
			t.Errorf("accepted impossible recorded paths %q", result)
		}
	}
	g := Grant{ID: "stage", Files: []string{"dir/a.go", "dirname/b.go"}, Tools: []string{find}}
	if g.AllowsFindResult("dir/a.go\ndir/c.go") || g.AllowsFindResult("dirn/") {
		t.Fatal("retained discovery paths escaped the live grant")
	}

	base, root := openWorkspaceTest(t)
	g.Files = nil
	for i := maxFiles - 1; i >= 0; i-- {
		file := fmt.Sprintf("f%02d-%s.go", i, strings.Repeat("x", 239))
		writeWorkspaceTest(t, base, file, "", 0600)
		g.Files = append(g.Files, file)
	}
	got, _, err := Prepare(t.Context(), root, g, find, "*.go")
	// 16 complete lexical paths fit; the next is represented only by the
	// truncation marker, not a misleading partial filename.
	rows := g.Files[16:]
	slices.Reverse(rows)
	want := strings.Join(rows, "\n") + truncated
	if err != nil || len(got) > MaxResultBytes || got != want || !ValidReadResult(find, "*.go", got) {
		t.Fatalf("unexpected bounded result (%d bytes, %v): %q", len(got), err, got)
	}
}

func TestWorkspaceCannotAccessHomeFiles(t *testing.T) {
	base, root := openWorkspaceTest(t)
	if err := root.WriteFile("secret.go", []byte("home only"), 0600); err != nil {
		t.Fatal(err)
	}
	g := Grant{ID: "stage", Files: []string{"secret.go"}, Tools: []string{readFile, editFile}}
	input := `{"path":"secret.go","old":"same","new":"changed"}`
	if result, _, err := Prepare(t.Context(), root, g, readFile, "secret.go"); result != "" || !errors.Is(err, errStageFile) {
		t.Fatalf("read fell back to the home file: %q, %v", result, err)
	}
	writeWorkspaceTest(t, base, "secret.go", "same", 0600)
	_, p, err := Prepare(t.Context(), root, g, editFile, input)
	if err != nil || p == nil {
		t.Fatalf("staged file is unavailable: %+v, %v", p, err)
	}
	// Give the home file the same digest as the reviewed staged file; after
	// the latter is removed, the approved edit must not reach the home file.
	if err := root.WriteFile("secret.go", []byte("same"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(base, "secret.go")); err != nil {
		t.Fatal(err)
	}
	if result, err := Apply(t.Context(), root, g, editFile, input, *p); result != "" || !errors.Is(err, errStageFile) {
		t.Fatalf("edit fell back to the home file: %q, %v", result, err)
	}
	if data, err := root.ReadFile("secret.go"); string(data) != "same" || err != nil {
		t.Fatalf("home file changed: %q, %v", data, err)
	}
}

func TestWorkspaceRejectsSymlinkedStageRoots(t *testing.T) {
	for _, link := range []string{"workspaces", "workspaces/stage"} {
		t.Run(link, func(t *testing.T) {
			base, root := openWorkspaceTest(t)
			writeWorkspaceTest(t, base, "a.go", "aliased", 0600)
			g := Grant{ID: "stage", Files: []string{"a.go"}, Tools: []string{readFile}}
			if result, _, err := Prepare(t.Context(), root, g, readFile, "a.go"); result != "aliased" || err != nil {
				t.Fatalf("regular stage fixture is not accessible: %q, %v", result, err)
			}
			if err := root.Rename(link, link+"-real"); err != nil {
				t.Fatal(err)
			}
			if err := root.Symlink(filepath.Base(link)+"-real", link); err != nil {
				t.Fatal(err)
			}
			if data, err := root.ReadFile("workspaces/stage/a.go"); string(data) != "aliased" || err != nil {
				t.Fatalf("stage alias does not resolve to the granted file: %q, %v", data, err)
			}
			if result, _, err := Prepare(t.Context(), root, g, readFile, "a.go"); result != "" || !errors.Is(err, errStage) {
				t.Fatalf("workspace followed a root symlink: %q, %v", result, err)
			}
		})
	}
}

func TestWorkspaceRejectsAliasesAndUnsafeFiles(t *testing.T) {
	base, root := openWorkspaceTest(t)
	if err := os.Mkdir(filepath.Join(base, "private"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "public"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(base, "public"), 0755); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceTest(t, base, "private/secret.go", "secret text", 0600)
	writeWorkspaceTest(t, base, "visible.go", "permitted text", 0600)
	writeWorkspaceTest(t, base, "public/private.go", "secret text", 0600)
	writeWorkspaceTest(t, base, "public.go", "secret text", 0644)
	writeWorkspaceTest(t, base, "readonly.go", "old", 0400)
	writeWorkspaceTest(t, base, "binary.go", "a\x00b", 0600)
	writeWorkspaceTest(t, base, "invalid.go", "a\xffb", 0600)
	writeWorkspaceTest(t, base, "oversized.go", strings.Repeat("a", maxFileBytes+1), 0600)
	if err := os.Symlink("private", filepath.Join(base, "directory-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("private/secret.go", filepath.Join(base, "symlink.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(base, "private/secret.go"), filepath.Join(base, "hardlink.go")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(base, "fifo.go"), 0600); err != nil {
		t.Fatal(err)
	}
	g := Grant{ID: "stage", Files: []string{"visible.go", "readonly.go"}, Tools: []string{readFile, search, editFile}}
	if result, _, err := Prepare(t.Context(), root, g, search, "text"); err != nil || result != "visible.go:1: permitted text\n" {
		t.Fatalf("search disclosed an ungranted file or missed the granted file: %q, %v", result, err)
	}
	if result, _, err := Prepare(t.Context(), root, g, readFile, "private/secret.go"); result != "" || !errors.Is(err, errNotGranted) {
		t.Fatalf("ungranted direct read: %q, %v", result, err)
	}
	if result, _, err := Prepare(t.Context(), root, g, readFile, "readonly.go"); err != nil || result != "old" {
		t.Fatalf("private read-only file was not readable: %q, %v", result, err)
	}
	if _, p, err := Prepare(t.Context(), root, g, editFile, `{"path":"readonly.go","old":"old","new":"new"}`); p != nil || !errors.Is(err, errStageFile) {
		t.Fatalf("read-only file could be edited: %+v, %v", p, err)
	}
	for _, tc := range []struct {
		path string
		err  error
	}{
		{"directory-link/secret.go", errStageFile}, {"symlink.go", errStageFile}, {"hardlink.go", errStageFile},
		{"fifo.go", errStageFile}, {"public/private.go", errStageFile}, {"public.go", errStageFile},
		{"binary.go", errFileText}, {"invalid.go", errFileText}, {"oversized.go", errFileSize},
	} {
		g.Files = []string{tc.path}
		for _, tool := range []string{readFile, search} {
			input := tc.path
			if tool == search {
				input = "secret"
			}
			if result, p, err := Prepare(t.Context(), root, g, tool, input); result != "" || p != nil || !errors.Is(err, tc.err) {
				t.Errorf("%s exposed unsafe %s: %q, %+v, %v", tool, tc.path, result, p, err)
			}
		}
	}
}

func TestWorkspaceTextResults(t *testing.T) {
	base, root := openWorkspaceTest(t)
	g := Grant{ID: "stage", Files: []string{"large.go", "syntax.go"}, Tools: []string{readFile, search, goDiagnostics, editFile}}
	prefix := strings.Repeat("x", MaxResultBytes-len(truncated)-1)
	large := prefix + "猫" + strings.Repeat("y", maxFileBytes-len(prefix)-len("猫"))
	writeWorkspaceTest(t, base, "large.go", large, 0600)
	writeWorkspaceTest(t, base, "syntax.go", "package p\n//line shadow.go:75\nvar =\n", 0600)
	if result, _, err := Prepare(t.Context(), root, g, readFile, "large.go"); result != prefix+truncated || err != nil {
		t.Errorf("read did not truncate on a UTF-8 boundary: %d bytes, %v", len(result), err)
	}
	if result, _, err := Prepare(t.Context(), root, g, search, "p\n//line"); result != "syntax.go:1: package p\n" || err != nil {
		t.Errorf("literal multiline search did not find its starting line: %q, %v", result, err)
	}
	if result, _, err := Prepare(t.Context(), root, g, search, "猫"); len(result) > MaxResultBytes || !utf8.ValidString(result) || !strings.HasPrefix(result, "large.go:1: ") || err != nil {
		t.Errorf("search result violated output or location bounds: %d bytes, %v", len(result), err)
	}
	if result, _, err := Prepare(t.Context(), root, g, goDiagnostics, "syntax.go"); !strings.HasPrefix(result, "syntax.go:3:") || strings.Contains(result, "shadow.go:") || err != nil {
		t.Errorf("diagnostics did not refer to the staged file: %q, %v", result, err)
	}
	if _, p, err := Prepare(t.Context(), root, g, editFile, `{"path":"large.go","old":"猫","new":"more"}`); p != nil || !errors.Is(err, errEditSize) {
		t.Errorf("oversized replacement was proposed: %+v, %v", p, err)
	}
}

func TestWorkspaceEditRejectsOverlapTamperingAndStaleContent(t *testing.T) {
	base, root := openWorkspaceTest(t)
	g := Grant{ID: "stage", Files: []string{"a.go"}, Tools: []string{editFile}}
	writeWorkspaceTest(t, base, "a.go", "aaa", 0600)
	if _, p, err := Prepare(t.Context(), root, g, editFile, `{"path":"a.go","old":"aa","new":"x"}`); p != nil || !errors.Is(err, errMatch) {
		t.Fatalf("accepted overlapping replacements: %+v, %v", p, err)
	}
	input := `{"path":"a.go","old":"aaa","new":""}`
	_, p, err := Prepare(t.Context(), root, g, editFile, input)
	if err != nil || p == nil || !ValidProposal(editFile, input, *p) {
		t.Fatalf("did not propose exact deletion: %+v, %v", p, err)
	}
	tampered := *p
	tampered.New = "injected"
	if _, err := Apply(t.Context(), root, g, editFile, input, tampered); !errors.Is(err, errProposal) {
		t.Fatalf("accepted tampered proposal: %v", err)
	}
	writeWorkspaceTest(t, base, "a.go", "changed aaa", 0600)
	if _, err := Apply(t.Context(), root, g, editFile, input, *p); !errors.Is(err, ErrStale) {
		t.Fatalf("accepted a stale proposal whose match is still present: %v", err)
	}
	if data, err := root.ReadFile("workspaces/stage/a.go"); string(data) != "changed aaa" || err != nil {
		t.Fatalf("failure changed staged content: %q, %v", data, err)
	}
}

func TestWorkspaceCheckProposalBindsDetachedCheckerAndContent(t *testing.T) {
	base, root := openWorkspaceTest(t)
	const path = "a.go"
	writeWorkspaceTest(t, base, path, "checked", 0600)
	g := Grant{ID: "stage", Files: []string{path}, Tools: []string{runCheck},
		Check: &Check{Path: "/bin/checker", Args: []string{"--one"}, SHA256: strings.Repeat("a", 64)}}
	result, p, err := Prepare(t.Context(), root, g, runCheck, path)
	if result != "" || err != nil || p == nil || !ValidProposal(runCheck, path, *p) {
		t.Fatalf("run_check did not produce a valid proposal: %q, %+v, %v", result, p, err)
	}
	g.Check.Args[0] = "--different"
	if _, err := Apply(t.Context(), root, g, runCheck, path, *p); !errors.Is(err, ErrStale) {
		t.Fatalf("changed checker arguments did not stale the approval: %v", err)
	}
	g.Check.Args[0] = "--one"
	writeWorkspaceTest(t, base, path, "different input", 0600)
	if _, err := Apply(t.Context(), root, g, runCheck, path, *p); !errors.Is(err, ErrStale) {
		t.Fatalf("changed check input did not stale the approval: %v", err)
	}
}

func TestWorkspaceSerializesCompetingEdits(t *testing.T) {
	base, root := openWorkspaceTest(t)
	if err := os.Mkdir(filepath.Join(base, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceTest(t, base, "sub/a.go", "before\nold\nafter\n", 0600)
	g := Grant{ID: "stage", Files: []string{"sub/a.go"}, Tools: []string{editFile}}
	type outcome struct {
		result string
		want   string
		err    error
	}
	ready := make(chan struct{})
	done := make(chan outcome, 2)
	ctx := t.Context()
	for _, replacement := range []string{"first", "second"} {
		input := `{"path":"sub/a.go","old":"old","new":"` + replacement + `"}`
		_, p, err := Prepare(ctx, root, g, editFile, input)
		if err != nil || p == nil {
			close(ready)
			t.Fatalf("missing competing proposal: %+v, %v", p, err)
		}
		go func() {
			<-ready
			result, err := Apply(ctx, root, g, editFile, input, *p)
			done <- outcome{result, "before\n" + replacement + "\nafter\n", err}
		}()
	}
	close(ready)
	first, second := <-done, <-done
	if first.err != nil {
		first, second = second, first
	}
	if first.result != "edit applied" || first.err != nil || !errors.Is(second.err, ErrStale) {
		t.Fatalf("competing approvals did not produce one edit and one stale decision: %+v, %+v", first, second)
	}
	if data, err := root.ReadFile("workspaces/stage/sub/a.go"); string(data) != first.want || err != nil {
		t.Fatalf("staged file did not contain the winner's precise replacement: %q, %v", data, err)
	}
	if file, err := root.Stat("workspaces/stage/sub/a.go"); err != nil || file.Mode() != 0600 {
		t.Fatalf("replacement lost private mode: %v, %v", file, err)
	}
	if entries, err := os.ReadDir(filepath.Join(base, "sub")); err != nil || len(entries) != 1 || entries[0].Name() != "a.go" {
		t.Fatalf("edit left staging files behind: %v, %v", entries, err)
	}
}

func TestWorkspaceCancelledEditDoesNotWaitForAnotherEdit(t *testing.T) {
	base, root := openWorkspaceTest(t)
	writeWorkspaceTest(t, base, "a.go", "before", 0600)
	g := Grant{ID: "stage", Files: []string{"a.go"}, Tools: []string{editFile}}
	const input = `{"path":"a.go","old":"before","new":"after"}`
	_, proposal, err := Prepare(t.Context(), root, g, editFile, input)
	if err != nil {
		t.Fatal(err)
	}

	editSlot <- struct{}{}
	defer func() { <-editSlot }()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := Apply(ctx, root, g, editFile, input, *proposal)
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, errCanceled) {
			t.Fatalf("queued edit returned %v instead of cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled edit did not return until the other edit released its slot")
	}
	if data, err := root.ReadFile("workspaces/stage/a.go"); err != nil || string(data) != "before" {
		t.Fatalf("cancelled edit changed the staged file: %q, %v", data, err)
	}
}
