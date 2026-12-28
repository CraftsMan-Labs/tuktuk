package workspace

import (
	"bytes"
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

func directoryPrefix(input string) string {
	if input == "." {
		return ""
	}
	return strings.TrimSuffix(input, "/") + "/"
}

// Only grant entries contribute names; never enumerate a directory on disk.
func listPaths(ctx context.Context, s stage, files []string, input string) (string, error) {
	prefix := directoryPrefix(input)
	var entries []string
	for _, file := range files {
		relative, ok := strings.CutPrefix(file, prefix)
		if !ok {
			continue
		}
		if i := strings.IndexByte(relative, '/'); i >= 0 {
			relative = relative[:i+1]
		}
		entries = append(entries, relative)
	}
	return renderPaths(ctx, s, entries, prefix)
}

func compileGrep(pattern string) (*regexp.Regexp, error) {
	if !ValidInput(search, pattern) || strings.ContainsAny(pattern, "\r\n") {
		return nil, errInput
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, errInput
	}
	return re, nil
}

func grepFiles(ctx context.Context, s stage, files []string, re *regexp.Regexp) (string, error) {
	var out strings.Builder
	for _, file := range files {
		data, err := s.read(ctx, file, false)
		if err != nil {
			return "", err
		}
		n := 0
		for line := range bytes.Lines(data) {
			if ctx.Err() != nil {
				return "", errCanceled
			}
			n++
			line = bytes.TrimSuffix(line, []byte("\n"))
			line = bytes.TrimSuffix(line, []byte("\r"))
			if !re.Match(line) {
				continue
			}
			prefix := file + ":" + strconv.Itoa(n) + ": "
			room := MaxResultBytes - len(truncated) - out.Len() - len(prefix)
			if room < 0 {
				out.WriteString(truncated)
				return out.String(), nil
			}
			out.WriteString(prefix)
			if len(line) >= room {
				out.Write(resultPrefix(line, room))
				out.WriteString(truncated)
				return out.String(), nil
			}
			out.Write(line)
			out.WriteByte('\n')
		}
	}
	if out.Len() == 0 {
		return noMatches, nil
	}
	return out.String(), nil
}

// Validate stored discovery rows without reopening staged files. When sending
// history, also check every returned name against the current grant.
func validRows(tool, input, result string, files []string) bool {
	if result == noMatches {
		return true
	}
	if !utf8.ValidString(result) || !textControlsOK(result) {
		return false
	}
	rows, short := strings.CutSuffix(result, truncated)
	if short && len(result) < MaxResultBytes-maxPathBytes-12 {
		return false
	}
	var last string
	count := 0
	for row := range strings.SplitSeq(strings.TrimSuffix(rows, "\n"), "\n") {
		var path string
		if tool == grep {
			name, rest, _ := strings.Cut(row, ":")
			number, _, ok := strings.Cut(rest, ": ")
			n, err := strconv.Atoi(number)
			if !ok || err != nil || n < 1 || n > maxFileBytes || !validPath(name) {
				return false
			}
			path = name
		} else {
			count++
			name := strings.TrimSuffix(row, "/")
			path = directoryPrefix(input) + row
			if count > maxFiles || row <= last || strings.Contains(name, "/") || !validPath(directoryPrefix(input)+name) {
				return false
			}
			last = row
		}
		if files != nil && !grantedEntry(files, path) {
			return false
		}
	}
	return true
}

func grantedEntry(files []string, path string) bool {
	if strings.HasSuffix(path, "/") {
		return slices.ContainsFunc(files, func(file string) bool { return strings.HasPrefix(file, path) })
	}
	return slices.Contains(files, path)
}

// AllowsBrowseResult applies current grants to a validated ls or grep result.
func (g Grant) AllowsBrowseResult(tool, input, result string) bool {
	return (tool == ls || tool == grep) && slices.Contains(g.Tools, tool) && len(g.Files) > 0 && validRows(tool, input, result, g.Files)
}
