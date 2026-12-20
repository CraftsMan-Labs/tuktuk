package pathsearch

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseQueryPinsLiteralNameWithoutScope(t *testing.T) {
	for _, name := range []string{"bear", `gummy "bears" *.go`, "café", strings.Repeat(`"`, maxNameBytes)} {
		want := Query{Kind: "file", Name: name}
		raw, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		if q, ok := ParseQuery(string(raw)); !ok || q != want {
			t.Fatalf("proposal did not preserve %q: %+v, %v", name, q, ok)
		}
	}
	for _, input := range []string{
		`null`, `[]`, `{"kind":"file"}`, `{"kind":"file","name":null}`,
		`{"Kind":"file","name":"wanted"}`, `{"kind":"file","name":"a","\u006eame":"b"}`,
		`{"kind":"file","name":"wanted","scope":"home"}`, `{"kind":"machine","name":"wanted"}`,
		`{"kind":"any","name":"/wanted"}`, `{"kind":"any","name":".."}`, `{"kind":"any","name":" x"}`,
		`{"kind":"any","name":"\u001b"}`, `{"kind":"any","name":"\ud800"}`,
		`{"name":"wanted","kind":"file"}`, `{"kind":"file", "name":"wanted"}`, `{"kind":"file","name":"wanted"}{}`,
		`{"kind":"file","name":"` + strings.Repeat("x", maxNameBytes+1) + `"}`,
	} {
		if q, ok := ParseQuery(input); ok {
			t.Errorf("accepted malformed stored query %q: %+v", input, q)
		}
	}
}

func TestPathSearchStemRanking(t *testing.T) {
	root := t.TempDir()
	q := Query{Kind: "folder", Name: "gummy"}
	s := search{query: q, needle: q.Name}
	for i := range maxRelated * 3 {
		name := fmt.Sprintf("an unrelated gummy occurrence %d.txt", i)
		writeSearchFile(t, filepath.Join(root, name))
		s.consider(root, name, "file")
	}
	stem := filepath.Join(root, "Gummy.py")
	writeSearchFile(t, stem)
	s.consider(root, filepath.Base(stem), "file")

	rendered, complete := s.result(root)
	if !complete {
		t.Fatal("unexpected incomplete scan")
	}
	for _, text := range []string{rendered, Find(t.Context(), root, q)} {
		if !strings.Contains(text, "No exact folder match") || !strings.Contains(text, "Similar names (not exact matches):\nfile  "+stem+"\n") {
			t.Fatal(text)
		}
	}
	folder := filepath.Join(root, "GuMmY")
	mkdirSearchPath(t, folder)
	if text := Find(t.Context(), root, q); !strings.Contains(text, "Exact matches:\nfolder  "+folder+"\n") || strings.Contains(text, stem) {
		t.Fatal(text)
	}
}

func TestPathSearchSkipsLinksAndMachineRoots(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	for _, name := range []string{"proc", "sys", "dev", "run"} {
		mkdirSearchPath(t, filepath.Join(root, name, "gummy"))
	}
	mkdirSearchPath(t, filepath.Join(outside, "inside", "gummy"))
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "inside", "gummy"), filepath.Join(root, "gummy")); err != nil {
		t.Fatal(err)
	}
	wanted := filepath.Join(root, "work", "proc", "gummy")
	mkdirSearchPath(t, wanted)
	q := Query{Kind: "any", Name: "gummy"}
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	s := search{query: q, needle: q.Name, remaining: maxEntries}
	s.walk(t.Context(), dir, root, 0, true)
	if text, complete := s.result(root); !complete || !strings.Contains(text, "folder  "+wanted+"\n") || strings.Count(text, "\nfolder  ") != 1 || strings.Contains(text, "\nfile  ") {
		t.Fatal(text)
	}
	for _, linkedRoot := range []string{link, filepath.Join(link, "inside")} {
		if text, complete := FindResult(t.Context(), linkedRoot, q); complete || !strings.Contains(text, "Cannot open the search root") {
			t.Fatal(text)
		}
	}
}

func TestPathSearchOutputLimit(t *testing.T) {
	root := t.TempDir()
	for i := range maxMatches + 2 {
		prefix := fmt.Sprintf("%02d-%s", i, strings.Repeat("x", 210))
		mkdirSearchPath(t, filepath.Join(root, prefix, prefix, prefix, "gummy"))
	}
	text, complete := FindResult(t.Context(), root, Query{Kind: "folder", Name: "gummy"})
	if complete || len(text) > maxText || !strings.Contains(text, "\nfolder  ") || !strings.Contains(text, "output limit reached") {
		t.Fatal("expected bounded output with an omission notice; bytes:", len(text))
	}
}

func TestPathSearchEscapesUnsafePathDisplay(t *testing.T) {
	root := t.TempDir()
	unsafePath := filepath.Join(root, "control\x1b[2J\nsequence", "gummy")
	mkdirSearchPath(t, filepath.Dir(unsafePath))
	writeSearchFile(t, unsafePath)
	text := Find(t.Context(), root, Query{Kind: "file", Name: "gummy"})
	if strings.ContainsRune(text, '\x1b') || !strings.Contains(text, `control\x1b[2J\nsequence/gummy`) {
		t.Fatal(text)
	}
}

func TestPathSearchCancellationAndEntryBudget(t *testing.T) {
	root := t.TempDir()
	for i := range 8 {
		writeSearchFile(t, filepath.Join(root, fmt.Sprintf("gummy%d", i)))
	}
	q := Query{Kind: "file", Name: "gummy"}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if text, complete := FindResult(ctx, root, q); complete || !strings.Contains(text, "Partial results") || strings.Contains(text, "\nfile  ") {
		t.Fatal(text)
	}
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	s := search{query: q, needle: q.Name, remaining: 2}
	s.walk(t.Context(), dir, root, 0, false)
	if text, complete := s.result(root); complete || !strings.Contains(text, "Partial results") || strings.Count(text, "\nfile  ") != 2 {
		t.Fatal(text)
	}
}

func mkdirSearchPath(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
}

func writeSearchFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("private file contents"), 0600); err != nil {
		t.Fatal(err)
	}
}
