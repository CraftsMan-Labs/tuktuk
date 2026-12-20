// Package pathsearch looks up local names without opening file contents.
package pathsearch

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

type Query struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

func (q Query) Valid() bool {
	return (q.Kind == "folder" || q.Kind == "file" || q.Kind == "any") && q.Name != "" && len(q.Name) <= 255 &&
		q.Name != "." && q.Name != ".." && !strings.Contains(q.Name, "/") && utf8.ValidString(q.Name) &&
		strings.TrimSpace(q.Name) == q.Name && strings.IndexFunc(q.Name, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}

// Command is a proposal for the operator. It never grants a model access.
func (q Query) Command() string {
	name := q.Name
	if strings.IndexFunc(name, func(r rune) bool { return r == '"' || unicode.IsSpace(r) }) >= 0 {
		name = `"` + name + `"`
	}
	return "/find " + q.Kind + " " + name
}

const (
	maxMatches = 20
	maxRelated = 8
	maxEntries = 10_000_000
	maxDepth   = 80
	maxText    = 8 << 10
	dirFlags   = syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	oPath      = 0x200000 // Linux O_PATH
)

type match struct {
	path, kind string
	rank       int
}

type search struct {
	query              Query
	needle             string
	exact, related     []match
	remaining, skipped int
	limited            bool
}

func Find(ctx context.Context, root string, q Query) string {
	if !q.Valid() || !filepath.IsAbs(root) {
		return "Invalid local search."
	}
	root = filepath.Clean(root)
	s := search{query: q, needle: strings.ToLower(q.Name), remaining: maxEntries}
	dir, err := openRoot(ctx, root)
	if err != nil {
		if ctx.Err() != nil {
			s.limited = true
			return s.result(root)
		}
		return "Cannot open the search root without following symlinks or exceeding permissions."
	}
	defer dir.Close()
	s.walk(ctx, dir, root, 0, root == "/")
	return s.result(root)
}

// Resolve every component without following symlinks. Ancestors only need
// search permission; require read permission on the selected root itself.
func openRoot(ctx context.Context, root string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fd, err := syscall.Open("/", dirFlags|oPath, 0)
	if err != nil {
		return nil, err
	}
	defer func() { syscall.Close(fd) }()
	if root != "/" {
		for part := range strings.SplitSeq(root[1:], "/") {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			child, err := syscall.Openat(fd, part, dirFlags|oPath, 0)
			if err != nil {
				return nil, err
			}
			syscall.Close(fd)
			fd = child
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	readable, err := syscall.Openat(fd, ".", dirFlags|syscall.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(readable), root), nil
}

func (s *search) result(root string) string {
	const omitted = "\nAdditional matches omitted: output limit reached.\n"
	var b strings.Builder
	shownRoot := display(root)
	if len(shownRoot) > maxText/4 {
		shownRoot = "(root path too long to display)"
	}
	fmt.Fprintf(&b, "Local search under %s\n", shownRoot)
	if s.limited {
		b.WriteString("Partial results: search limit reached.\n")
	}
	if s.skipped > 0 {
		fmt.Fprintf(&b, "Skipped %d inaccessible or deeply nested directories.\n", s.skipped)
	}
	results := s.exact
	if len(results) != 0 {
		b.WriteString("\nExact matches:\n")
	} else {
		label := s.query.Kind
		if label == "any" {
			label = "file or folder"
		}
		fmt.Fprintf(&b, "\nNo exact %s match for %q in the searched paths.\n", label, s.query.Name)
		results = s.related
		if len(results) != 0 {
			b.WriteString("\nSimilar names (not exact matches):\n")
		}
	}
	truncated := false
	for _, m := range results {
		p := display(m.path)
		if b.Len()+len(m.kind)+len(p)+3 > maxText-len(omitted) {
			truncated = true
			continue
		}
		b.WriteString(m.kind)
		b.WriteString("  ")
		b.WriteString(p)
		b.WriteByte('\n')
	}
	if truncated {
		b.WriteString(omitted)
	}
	return b.String()
}

func display(path string) string {
	if !utf8.ValidString(path) || strings.IndexFunc(path, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return strconv.QuoteToASCII(path)
	}
	return path
}

// Open children relative to the parent descriptor with O_NOFOLLOW. Checking
// DirEntry alone would allow a concurrent rename to redirect the search.
func (s *search) walk(ctx context.Context, dir *os.File, path string, depth int, machineRoot bool) {
	for !s.limited {
		if s.remaining == 0 || ctx.Err() != nil {
			s.limited = true
			return
		}
		entries, err := dir.ReadDir(128)
		if ctx.Err() != nil {
			s.limited = true
			return
		}
		for _, entry := range entries {
			if s.limited || s.remaining == 0 || ctx.Err() != nil {
				s.limited = true
				return
			}
			s.remaining--
			name := entry.Name()
			if machineRoot {
				switch name {
				case "proc", "sys", "dev", "run":
					continue
				}
			}
			kind := "file"
			if entry.IsDir() {
				kind = "folder"
			} else if !entry.Type().IsRegular() {
				continue
			}
			s.consider(path, name, kind)
			if s.limited {
				return
			}
			if kind == "folder" {
				if s.remaining == 0 {
					s.limited = true
					return
				}
				if depth >= maxDepth {
					s.skipped++
					continue
				}
				childPath := filepath.Join(path, name)
				fd, err := syscall.Openat(int(dir.Fd()), name, dirFlags|syscall.O_RDONLY, 0)
				if err != nil {
					s.skipped++
					continue
				}
				child := os.NewFile(uintptr(fd), childPath)
				s.walk(ctx, child, childPath, depth+1, false)
				child.Close()
			}
		}
		if err != nil {
			if err != io.EOF {
				s.skipped++
			}
			return
		}
	}
}

func (s *search) consider(parent, name, kind string) {
	exactName := strings.EqualFold(name, s.query.Name)
	if exactName && (s.query.Kind == "any" || s.query.Kind == kind) {
		s.exact = append(s.exact, match{path: filepath.Join(parent, name), kind: kind})
		s.limited = len(s.exact) == maxMatches
		return
	}
	if len(s.exact) != 0 {
		return
	}

	// An exact basename of the other kind, then an exact file stem, then
	// a substring. Keep looking for the better kinds after filling the list.
	rank := 2
	if exactName {
		rank = 0
	} else if kind == "file" {
		ext := filepath.Ext(name)
		if ext != "" && strings.EqualFold(name[:len(name)-len(ext)], s.query.Name) {
			rank = 1
		}
	}
	if len(s.related) == maxRelated && s.related[maxRelated-1].rank <= rank {
		return
	}
	if rank == 2 && !strings.Contains(strings.ToLower(name), s.needle) {
		return
	}
	i := len(s.related)
	if i < maxRelated {
		s.related = append(s.related, match{})
	} else {
		i--
	}
	for i > 0 && s.related[i-1].rank > rank {
		s.related[i] = s.related[i-1]
		i--
	}
	s.related[i] = match{path: filepath.Join(parent, name), kind: kind, rank: rank}
}
