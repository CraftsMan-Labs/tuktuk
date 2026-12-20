package workspace

import (
	"context"
	"os"
	"path"
	"slices"
	"strings"
)

const noMatches = "no matches"

type relativeGlob struct {
	pattern string
	dirs    bool
}

func parseGlob(input string) (relativeGlob, bool) {
	if len(input) > maxInputBytes {
		return relativeGlob{}, false
	}
	pattern, dirs := strings.CutSuffix(input, "/")
	for part := range strings.SplitSeq(pattern, "/") {
		if part == "" || part == "." || part == ".." {
			return relativeGlob{}, false
		}
		for i := range len(part) {
			b := part[i]
			if !nameByte(b) && b != '.' && b != '*' && b != '?' && b != '[' && b != ']' && b != '^' {
				return relativeGlob{}, false
			}
		}
		if _, err := path.Match(part, ""); err != nil {
			return relativeGlob{}, false
		}
	}
	return relativeGlob{pattern: pattern, dirs: dirs}, true
}

func (g relativeGlob) matches(name string) bool {
	if !strings.Contains(g.pattern, "/") {
		_, base := path.Split(name)
		ok, _ := path.Match(g.pattern, base)
		return ok
	}
	// A full ** segment can consume zero or more path components. Keep the
	// latest such segment for retries instead of branching recursively.
	pattern := g.pattern
	var retryPattern, retryName string
	for name != "" {
		part, tail, _ := strings.Cut(pattern, "/")
		if part == "**" {
			retryPattern, retryName = tail, name
			pattern = tail
			continue
		}
		component, rest, _ := strings.Cut(name, "/")
		if ok, _ := path.Match(part, component); ok {
			pattern, name = tail, rest
			continue
		}
		if retryName == "" {
			return false
		}
		_, retryName, _ = strings.Cut(retryName, "/")
		if retryName == "" {
			return retryPattern == ""
		}
		pattern, name = retryPattern, retryName
	}
	for part := range strings.SplitSeq(pattern, "/") {
		if part != "" && part != "**" {
			return false
		}
	}
	return true
}

func findPaths(ctx context.Context, s stage, files []string, pattern relativeGlob) (string, error) {
	var matches []string
	for _, file := range files {
		if ctx.Err() != nil {
			return "", errCanceled
		}
		if pattern.dirs {
			// A directory is exposed only as an ancestor of a listed file.
			// Neither staging nor a glob recursively grants its other entries.
			for i := range len(file) {
				if file[i] == '/' && pattern.matches(file[:i]) {
					matches = append(matches, file[:i+1])
				}
			}
		} else if pattern.matches(file) {
			matches = append(matches, file)
		}
	}
	slices.Sort(matches)
	var out strings.Builder
	for _, match := range slices.Compact(matches) {
		if ctx.Err() != nil {
			return "", errCanceled
		}
		if out.Len()+1+len(match) > MaxResultBytes-len(truncated) {
			out.WriteString(truncated)
			break
		}
		if err := checkFindPath(s, match, pattern.dirs); err != nil {
			return "", err
		}
		if out.Len() != 0 {
			out.WriteByte('\n')
		}
		out.WriteString(match)
	}
	if out.Len() == 0 {
		return noMatches, nil
	}
	return out.String(), nil
}

func checkFindPath(s stage, name string, dir bool) error {
	f, err := s.file(strings.TrimSuffix(name, "/"))
	if err != nil {
		return err
	}
	defer f.close()
	var entry *os.File
	if dir {
		entry, err = openPrivateDir(f.dir, f.name, f.mount, f.uid)
	} else {
		entry, err = f.pin(false)
	}
	if err != nil {
		return err
	}
	entry.Close()
	return nil
}

func (g relativeGlob) validResult(result string) bool {
	if result == noMatches {
		return true
	}
	rows, shortened := strings.CutSuffix(result, truncated)
	if shortened && MaxResultBytes-len(result) >= maxPathBytes+1 {
		return false
	}
	var last string
	n := 0
	for row := range strings.SplitSeq(rows, "\n") {
		name, dir := strings.CutSuffix(row, "/")
		if dir != g.dirs || row <= last || !validPath(name) || !g.matches(name) {
			return false
		}
		last = row
		n++
	}
	return g.dirs || n <= maxFiles && (!shortened || n < maxFiles)
}

// AllowsFindResult rechecks the paths in an already validated discovery result
// against the current explicit grant before the model receives the history.
func (g Grant) AllowsFindResult(result string) bool {
	if !slices.Contains(g.Tools, find) {
		return false
	}
	if result == noMatches {
		return true
	}
	rows, _ := strings.CutSuffix(result, truncated)
	for row := range strings.SplitSeq(rows, "\n") {
		if strings.HasSuffix(row, "/") {
			if !slices.ContainsFunc(g.Files, func(file string) bool { return strings.HasPrefix(file, row) }) {
				return false
			}
		} else if !slices.Contains(g.Files, row) {
			return false
		}
	}
	return true
}
