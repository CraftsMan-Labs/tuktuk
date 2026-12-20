package pathsearch

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestFindFilesOffersOnlyDisplayedEligibleExactFiles(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	t.Setenv("TUKTUK_HOME", state)
	want := filepath.Join(root, "work", "Gummy.py")
	second := filepath.Join(root, "other", "gummy.py")
	private := []string{
		filepath.Join(root, ".ssh", "gummy.py"),
		filepath.Join(root, "credentials", "gummy.py"),
		filepath.Join(state, "gummy.py"),
	}
	for _, path := range append(private, want, second, filepath.Join(root, "gummy.py.bak")) {
		writeShareFile(t, path, "print('unique source contents')\n")
	}
	writeShareFile(t, filepath.Join(root, "binary", "gummy.py"), "x\x00y")
	mkdirSearchPath(t, filepath.Join(root, "folder", "gummy.py"))
	if err := os.Symlink(want, filepath.Join(root, "gummy.py")); err != nil {
		t.Fatal(err)
	}
	query := Query{Kind: "any", Name: "gummy.py"}
	text, complete, files := FindFiles(t.Context(), root, query)
	if !complete || !slices.Contains(files, want) || !slices.Contains(files, second) || len(files) != 2 {
		t.Fatalf("wrong selectable files: %v, complete=%v\n%s", files, complete, text)
	}
	for _, path := range files {
		if !strings.Contains(text, "file  "+path+"\n") {
			t.Fatalf("undisplayed selectable file %q", path)
		}
	}
	for _, path := range private {
		if strings.Contains(text, path) || !strings.Contains(Find(t.Context(), root, query), path) {
			t.Fatalf("path %q should be excluded only from sharing review", path)
		}
	}
	if strings.Contains(text, "unique source contents") {
		t.Fatalf("search returned file contents: %s", text)
	}
	if _, _, related := FindFiles(t.Context(), root, Query{Kind: "file", Name: "gummy"}); len(related) != 0 {
		t.Fatalf("similar names were selectable: %v", related)
	}
}

func TestFindFilesDoesNotOfferMatchesOmittedByDisplayLimit(t *testing.T) {
	root := t.TempDir()
	for i := range maxMatches {
		part := strings.Repeat(string(rune('a'+i)), 190)
		writeShareFile(t, filepath.Join(root, part, part, part, "gummy.py"), "print(1)\n")
	}
	text, complete, files := FindFiles(t.Context(), root, Query{Kind: "file", Name: "gummy.py"})
	if complete || len(files) == 0 || len(files) >= maxMatches || len(files) != strings.Count(text, "\nfile  ") || !strings.Contains(text, "output limit reached") {
		t.Fatalf("expected only displayed matches, got %d files, complete=%v\n%s", len(files), complete, text)
	}
	for _, path := range files {
		if !strings.Contains(text, "file  "+path+"\n") {
			t.Fatalf("undisplayed selectable file %q", path)
		}
	}
}

func TestReadSharedRejectsIneligibleFiles(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	t.Setenv("TUKTUK_HOME", state)
	for _, test := range []struct{ path, contents string }{
		{".env.txt", "safe-looking text"},
		{".config/gummy.py", "safe-looking text"},
		{"state/gummy.py", "safe-looking text"},
		{"service-credentials.json", "safe-looking text"},
		{"unsafe\x1b/gummy.py", "safe-looking text"},
		{"unsupported.pem", "safe-looking text"},
		{"empty.py", ""},
		{"binary.py", "hello\x00world"},
		{"invalid.py", "hello\xffworld"},
		{"escape.py", "hello\x1b[2Jworld"},
		{"bidi.py", "hello\u202eworld"},
		{"carriage.py", "hello\rworld"},
		{"large.py", strings.Repeat("x", maxSourceBytes+1)},
		{"unsafe-tail.py", strings.Repeat("x", maxText+1) + "\x00"},
	} {
		path := filepath.Join(root, test.path)
		writeShareFile(t, path, test.contents)
		rejectShare(t, path)
	}
	file := filepath.Join(root, "work", "good.py")
	writeShareFile(t, file, "print(1)\n")
	link := filepath.Join(root, "linked.py")
	linkedDir := filepath.Join(root, "linked-dir")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(file), linkedDir); err != nil {
		t.Fatal(err)
	}
	rejectShare(t, link)
	rejectShare(t, filepath.Join(linkedDir, filepath.Base(file)))
	rejectShare(t, filepath.Dir(file)+"/../work/good.py")
	fifo := filepath.Join(root, "pipe.py")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	rejectShare(t, fifo)
	hard := filepath.Join(root, "hard.py")
	if err := os.Link(file, hard); err != nil {
		t.Fatal(err)
	}
	rejectShare(t, hard)
	rejectShare(t, file)
}

func TestReadSharedFormatsBoundedEvidence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gummy.py")
	writeShareFile(t, path, "def gummy():\r\n\treturn 'café'\r\n")
	result, err := ReadShared(t.Context(), path)
	if want := SharedPrefix + "def gummy():\n\treturn 'café'\n"; err != nil || result != want || !ValidShared(result) {
		t.Fatalf("wrong unabridged result: %q, %v", result, err)
	}
	// The byte budget would cut the first emoji in the middle.
	prefix := strings.Repeat("a", maxText-len(SharedPrefix)-len(SharedTruncatedSuffix)-1)
	writeShareFile(t, path, prefix+strings.Repeat("🧪", 100))
	result, err = ReadShared(t.Context(), path)
	if want := SharedPrefix + prefix + SharedTruncatedSuffix; err != nil || result != want || !ValidShared(result) || len(result) > maxText {
		t.Fatalf("wrong clipped result: %d bytes, %v", len(result), err)
	}
	for _, forged := range []string{
		"Local search completed.", SharedPrefix, SharedPrefix + "x\x1b", SharedPrefix + "x\u202e", SharedPrefix + "x\xff",
		SharedPrefix + strings.Repeat("x", maxText-len(SharedPrefix)+1),
	} {
		if ValidShared(forged) {
			t.Errorf("accepted malformed share result (%d bytes)", len(forged))
		}
	}
}

func TestReadCandidateRejectsChangesAndSameContentReplacement(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "work", "gummy.py")
	state := filepath.Join(root, "state")
	private := filepath.Join(state, "gummy.py")
	writeShareFile(t, private, "private contents\n")
	writeShareFile(t, path, "print(1)\n")
	scan := func() Candidate {
		t.Helper()
		text, complete, files := FindFilesExcept(t.Context(), root, Query{Kind: "file", Name: "gummy.py"}, state)
		if !complete || len(files) != 1 || files[0].Path != path || strings.Contains(text, private) {
			t.Fatalf("unexpected candidates: %v\n%s", files, text)
		}
		return files[0]
	}
	candidate := scan()
	if result, err := ReadCandidate(t.Context(), candidate); err != nil || result != SharedPrefix+"print(1)\n" {
		t.Fatalf("unchanged file was not shareable: %q, %v", result, err)
	}
	writeShareFile(t, path, "print(2)\n")
	if result, err := ReadCandidate(t.Context(), candidate); err == nil || result != "" {
		t.Fatalf("shared candidate after edit: %q, %v", result, err)
	}
	candidate = scan()
	replacement := filepath.Join(filepath.Dir(path), "another.py")
	writeShareFile(t, replacement, "print(2)\n")
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if result, err := ReadCandidate(t.Context(), candidate); err == nil || result != "" {
		t.Fatalf("shared candidate after inode replacement: %q, %v", result, err)
	}
}

func writeShareFile(t *testing.T, path, contents string) {
	t.Helper()
	mkdirSearchPath(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func rejectShare(t *testing.T, path string) {
	t.Helper()
	if result, err := ReadShared(t.Context(), path); err == nil || result != "" {
		t.Errorf("shared ineligible file %q: %q, %v", path, result, err)
	}
}
