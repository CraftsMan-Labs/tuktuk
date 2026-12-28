package workspace

import (
	"errors"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBrowseOnlyGrantedFiles(t *testing.T) {
	base, root := openWorkspaceTest(t)
	if err := os.Mkdir(base+"/src", 0700); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceTest(t, base, "src/a.go", "package a\r\nfunc Demo() {}\r\n", 0600)
	writeWorkspaceTest(t, base, "src/b.go", "// func Example", 0600)
	writeWorkspaceTest(t, base, "src/private.go", "func Private()", 0600)
	writeWorkspaceTest(t, base, "notes", strings.Repeat("猫", 2000), 0600)
	g := Grant{ID: "stage", Files: []string{"src/b.go", "notes", "src/a.go"}, Tools: []string{read, grep, ls}}
	for _, tc := range []struct{ tool, input, want string }{
		{ls, ".", "notes\nsrc/"}, {ls, "src/", "a.go\nb.go"}, {ls, "other", noMatches},
		{grep, `^func [A-Z]`, "src/a.go:2: func Demo() {}\n"}, {grep, `Private`, noMatches},
		{read, "src/b.go", "// func Example"},
	} {
		got, p, err := Prepare(t.Context(), root, g, tc.tool, tc.input)
		if err != nil || p != nil || got != tc.want || !ValidReadResult(tc.tool, tc.input, got) || tc.tool != read && !g.AllowsBrowseResult(tc.tool, tc.input, got) {
			t.Fatalf("%s %q: %q %v %v", tc.tool, tc.input, got, p, err)
		}
	}
	for _, tc := range [][2]string{{ls, "../src"}, {grep, "["}, {grep, strings.Repeat("a", 513)}, {read, "src/private.go"}, {readFile, "notes"}, {search, "Demo"}} {
		if text, _, err := Prepare(t.Context(), root, g, tc[0], tc[1]); err == nil || text != "" {
			t.Fatalf("allowed %q: %q", tc, text)
		}
	}
	if g.AllowsBrowseResult(ls, "src", "private.go") || g.AllowsBrowseResult(grep, "x", "src/private.go:1: x\n") || ValidReadResult(ls, ".", "src/a.go") {
		t.Fatal("history admitted unlisted or indirect paths")
	}
	text, _, err := Prepare(t.Context(), root, g, grep, "猫")
	if err != nil || !strings.HasSuffix(text, truncated) || !utf8.ValidString(text) || !ValidReadResult(grep, "猫", text) || !g.AllowsBrowseResult(grep, "猫", text) {
		t.Fatal("bad truncated grep result", len(text), err)
	}
	if err := os.Remove(base + "/src/a.go"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("private.go", base+"/src/a.go"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][2]string{{ls, "src"}, {grep, "Private"}, {read, "src/a.go"}} {
		if text, _, err := Prepare(t.Context(), root, g, tc[0], tc[1]); err == nil || errors.Is(err, errInput) || text != "" {
			t.Fatalf("did not reject link for %q: %q %v", tc, text, err)
		}
	}
}
