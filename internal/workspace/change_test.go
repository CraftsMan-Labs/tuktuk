package workspace

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestChangeOriginalOffsetsAndExactApproval(t *testing.T) {
	base, root := openWorkspaceTest(t)
	g := Grant{ID: "stage", Files: []string{"notes"}, Tools: []string{edit, write}}
	const original = "prefix one α two suffix"
	writeWorkspaceTest(t, base, "notes", original, 0600)
	const input = `{"path":"notes","edits":[{"oldText":"two","newText":"one"},{"oldText":"one","newText":""}]}`
	_, p, err := Prepare(t.Context(), root, g, edit, input)
	if err != nil || p == nil || p.Old != "one α two" || p.New != " α one" || p.WholeFile || !ValidProposal(edit, input, *p) {
		t.Fatalf("bad combined review: %+v %v", p, err)
	}
	forged := *p
	forged.New = "unreviewed"
	if _, err := Apply(t.Context(), root, g, edit, input, forged); !errors.Is(err, errProposal) {
		t.Fatal("edited the wrong span", err)
	}
	legacy := g
	legacy.Tools = []string{editFile}
	if _, err := Apply(t.Context(), root, legacy, edit, input, *p); !errors.Is(err, errNotGranted) {
		t.Fatal("old permission authorized a new tool", err)
	}
	if result, err := Apply(t.Context(), root, g, edit, input, *p); result != "edit applied" || err != nil {
		t.Fatal(result, err)
	}
	if v, err := os.ReadFile(base + "/notes"); err != nil || string(v) != "prefix  α one suffix" {
		t.Fatal("replacements were not simultaneous", string(v), err)
	}
	for _, text := range []string{"", "filled"} {
		input := `{"path":"notes","content":"` + text + `"}`
		_, p, err := Prepare(t.Context(), root, g, write, input)
		if err != nil || p == nil || !p.WholeFile || p.New != text || !ValidProposal(write, input, *p) {
			t.Fatalf("bad overwrite review: %+v %v", p, err)
		}
		forged := *p
		forged.Old += "x"
		if ValidProposal(write, input, forged) {
			t.Fatal("review evidence did not match file digest")
		}
		if _, err := Apply(t.Context(), root, g, write, input, *p); err != nil {
			t.Fatal(err)
		}
		if v, err := os.ReadFile(base + "/notes"); err != nil || string(v) != text {
			t.Fatal("incorrect whole file", string(v), err)
		}
	}
}

func TestChangeRefusesUnsafeRequests(t *testing.T) {
	base, root := openWorkspaceTest(t)
	g := Grant{ID: "stage", Files: []string{"notes", "long", "missing", "locked"}, Tools: []string{edit, write}}
	writeWorkspaceTest(t, base, "notes", "abc aaa", 0600)
	writeWorkspaceTest(t, base, "locked", "private", 0400)
	writeWorkspaceTest(t, base, "long", "start"+strings.Repeat("x", MaxResultBytes)+"end", 0600)
	for _, tc := range [][2]string{
		{edit, `{"path":"notes","edits":[{"oldText":"aa","newText":"y"}]}`},
		{edit, `{"path":"notes","edits":[{"oldText":"ab","newText":"y"},{"oldText":"bc","newText":"z"}]}`},
		{edit, `{"path":"notes","edits":[{"oldText":"abc","newText":null}]}`},
		{edit, `{"path":"long","edits":[{"oldText":"start","newText":"y"},{"oldText":"end","newText":"z"}]}`},
		{write, `{"path":"notes","content":"x","extra":false}`},
		{write, `{"path":"notes","content":"x","content":"y"}`},
		{write, `{"path":"notes","content":"\u0000"}`},
		{write, `{"path":"notes","content":"` + strings.Repeat("a", 512) + `"}`},
		{write, `{"path":"long","content":"x"}`},
		{write, `{"path":"missing","content":"x"}`},
		{write, `{"path":"locked","content":"x"}`},
		{write, `{"path":"../notes","content":"x"}`},
		{write, `{"path":"ungranted","content":"x"}`},
	} {
		if _, p, err := Prepare(t.Context(), root, g, tc[0], tc[1]); err == nil || p != nil {
			t.Fatalf("unsafe proposal: %s %s", tc[0], tc[1])
		}
	}
}
