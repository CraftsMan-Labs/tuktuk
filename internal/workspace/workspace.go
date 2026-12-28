// Package workspace implements bounded tools over explicitly staged files.
package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	MaxResultBytes = 4096
	maxInputBytes  = 512
	maxFileBytes   = 64 << 10
	maxPathBytes   = 256
	maxFiles       = 32
)

const truncated = "\n[truncated]"

const (
	readFile      = "read_file"
	read          = "read"
	ls            = "ls"
	grep          = "grep"
	search        = "search"
	find          = "find"
	goDiagnostics = "go_diagnostics"
	edit          = "edit"
	write         = "write"
	editFile      = "edit_file"
	runCheck      = "run_check"
)

var (
	errNotGranted = errors.New("workspace action is not granted")
	errInput      = errors.New("invalid workspace tool input")
	errProposal   = errors.New("invalid workspace proposal")
	errMatch      = errors.New("workspace edit must match exactly once")
	errEditSize   = errors.New("workspace edit would exceed the file size limit")
	errCanceled   = errors.New("workspace action was canceled")
	errCheck      = errors.New("workspace check failed")
	editSlot      = make(chan struct{}, 1)
)

// ErrStale means the approved file digest or checker no longer matches.
var ErrStale = errors.New("workspace proposal is stale")

type Grant struct {
	ID    string   `json:"id"`
	Files []string `json:"files"`
	Tools []string `json:"tools"`
	Check *Check   `json:"check,omitempty"`
}

type Proposal struct {
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	Old       string `json:"old,omitempty"`
	New       string `json:"new,omitempty"`
	Check     *Check `json:"check,omitempty"`
	WholeFile bool   `json:"wholeFile,omitzero"`
}

func IsTool(name string) bool {
	switch name {
	case read, ls, grep, readFile, search, find, goDiagnostics, edit, write, editFile, runCheck:
		return true
	default:
		return false
	}
}

func (g Grant) Valid() bool {
	if len(g.ID) == 0 || len(g.ID) > 64 || len(g.Files) == 0 || len(g.Files) > maxFiles || len(g.Tools) == 0 {
		return false
	}
	for i := range len(g.ID) {
		if !nameByte(g.ID[i]) {
			return false
		}
	}
	for i, path := range g.Files {
		if !validPath(path) || slices.Contains(g.Files[:i], path) {
			return false
		}
	}
	for i, tool := range g.Tools {
		if !IsTool(tool) || slices.Contains(g.Tools[:i], tool) {
			return false
		}
	}
	if slices.Contains(g.Tools, runCheck) {
		return g.Check != nil && g.Check.Valid()
	}
	return g.Check == nil
}

// Allows checks the requested workspace permissions. Pure tools and operator
// Find are authorized independently and cannot be part of a workspace grant.
func (g Grant) Allows(tools []string) bool {
	for _, tool := range tools {
		switch tool {
		case "calculate", "text_stats", "find_path":
		default:
			if !IsTool(tool) || !slices.Contains(g.Tools, tool) {
				return false
			}
		}
	}
	return true
}

func nameByte(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '_' || b == '-'
}

func validPath(path string) bool {
	if len(path) == 0 || len(path) > maxPathBytes {
		return false
	}
	for part := range strings.SplitSeq(path, "/") {
		if len(part) == 0 || len(part) > 255 || !nameByte(part[0]) {
			return false
		}
		for i := 1; i < len(part); i++ {
			if part[i] != '.' && !nameByte(part[i]) {
				return false
			}
		}
	}
	return true
}

// UTF-8 validation is done separately. Only tab, CR, and LF are allowed among
// C0/C1 controls; C1 controls use the two-byte UTF-8 encoding starting with C2.
func textControlsOK[S ~string | ~[]byte](s S) bool {
	for i := range len(s) {
		b := s[i]
		if b < ' ' && b != '\t' && b != '\r' && b != '\n' || b == 0x7f ||
			b == 0xc2 && i+1 < len(s) && s[i+1] >= 0x80 && s[i+1] <= 0x9f {
			return false
		}
	}
	return true
}

func ValidInput(tool, input string) bool {
	switch tool {
	case edit, write:
		_, ok := parseChange(tool, input)
		return ok
	case editFile:
		_, _, _, ok := EditFields(input)
		return ok
	case ls:
		return input == "." || validPath(strings.TrimSuffix(input, "/"))
	case grep:
		_, err := compileGrep(input)
		return err == nil
	case search:
		return input != "" && len(input) <= maxInputBytes && utf8.ValidString(input) && textControlsOK(input)
	case find:
		_, ok := parseGlob(input)
		return ok
	case read, readFile, goDiagnostics, runCheck:
		return validPath(input)
	default:
		return false
	}
}

// ValidReadResult checks the shape of a recorded read without accessing files.
func ValidReadResult(tool, input, result string) bool {
	if len(result) > MaxResultBytes {
		return false
	}
	switch tool {
	case find:
		pattern, ok := parseGlob(input)
		return ok && pattern.validResult(result)
	case ls, grep:
		return ValidInput(tool, input) && validRows(tool, input, result, nil)
	case read, readFile, search, goDiagnostics:
		// Keep the recorded v1 text checks unchanged for old journals.
		return ValidInput(tool, input) && strings.IndexByte(result, 0) < 0
	default:
		return false
	}
}

// EditFields returns the three strict, decoded input strings for policy inspection.
func EditFields(input string) (path, old, replacement string, ok bool) {
	if len(input) > maxInputBytes || !utf8.ValidString(input) {
		return "", "", "", false
	}
	var fields map[string]jsontext.Value
	if err := json.Unmarshal([]byte(input), &fields); err != nil || len(fields) != 3 {
		return "", "", "", false
	}
	decode := func(name string, into *string) bool {
		raw := fields[name]
		return raw.Kind() == '"' && json.Unmarshal(raw, into) == nil && textControlsOK(*into)
	}
	if !decode("path", &path) || !decode("old", &old) || !decode("new", &replacement) ||
		!validPath(path) || old == "" || old == replacement {
		return "", "", "", false
	}
	return path, old, replacement, true
}

// ValidProposal binds the snapshot to the initiating tool input without accessing
// the filesystem. Apply also checks the current grant and staged file contents.
func ValidProposal(tool, input string, p Proposal) bool {
	if len(p.SHA256) != sha256.Size*2 || p.WholeFile != (tool == write) {
		return false
	}
	for i := range len(p.SHA256) {
		b := p.SHA256[i]
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return false
		}
	}
	switch tool {
	case edit, write:
		return validChange(tool, input, p)
	case editFile:
		path, old, replacement, ok := EditFields(input)
		return ok && p.Path == path && p.Old == old && p.New == replacement && p.Check == nil
	case runCheck:
		return validPath(input) && p.Path == input && p.Old == "" && p.New == "" && p.Check != nil && p.Check.Valid()
	default:
		return false
	}
}

// Prepare reads from workspaces/<grant ID> beneath the opened TukTuk home.
func Prepare(ctx context.Context, root *os.Root, g Grant, tool, input string) (result string, p *Proposal, err error) {
	if ctx.Err() != nil {
		return "", nil, errCanceled
	}
	if !g.Valid() || !IsTool(tool) || !slices.Contains(g.Tools, tool) {
		return "", nil, errNotGranted
	}
	path := input
	var old, replacement string
	var change changeInput
	var glob relativeGlob
	var re *regexp.Regexp
	switch tool {
	case edit, write:
		var ok bool
		change, ok = parseChange(tool, input)
		if !ok {
			return "", nil, errInput
		}
		path = change.path
	case editFile:
		var ok bool
		path, old, replacement, ok = EditFields(input)
		if !ok {
			return "", nil, errInput
		}
	case grep:
		re, err = compileGrep(input)
		if err != nil {
			return "", nil, err
		}
	case find:
		var ok bool
		glob, ok = parseGlob(input)
		if !ok {
			return "", nil, errInput
		}
	default:
		if !ValidInput(tool, input) {
			return "", nil, errInput
		}
	}
	if tool != search && tool != find && tool != ls && tool != grep && !slices.Contains(g.Files, path) {
		return "", nil, errNotGranted
	}
	s, err := openStage(root, g.ID)
	if err != nil {
		return "", nil, err
	}
	defer s.root.Close()
	switch tool {
	case ls:
		result, err := listPaths(ctx, s, g.Files, input)
		return result, nil, err
	case grep:
		result, err := grepFiles(ctx, s, g.Files, re)
		return result, nil, err
	case search:
		result, err := searchFiles(ctx, s, g.Files, []byte(input))
		return result, nil, err
	case find:
		result, err := findPaths(ctx, s, g.Files, glob)
		return result, nil, err
	}
	data, err := s.read(ctx, path, tool == editFile || tool == edit || tool == write)
	if err != nil {
		return "", nil, err
	}
	switch tool {
	case read, readFile:
		if len(data) > MaxResultBytes {
			return string(resultPrefix(data, MaxResultBytes-len(truncated))) + truncated, nil, nil
		}
		return string(data), nil, nil
	case goDiagnostics:
		return syntaxDiagnostics(path, data), nil, nil
	case edit, write:
		start, end, text, err := change.span(data)
		if err != nil {
			return "", nil, err
		}
		return "", &Proposal{Path: path, SHA256: digest(data), Old: string(data[start:end]), New: text, WholeFile: tool == write}, nil
	case editFile:
		if _, err := editOffset(data, old, replacement); err != nil {
			return "", nil, err
		}
		return "", &Proposal{Path: path, SHA256: digest(data), Old: old, New: replacement}, nil
	case runCheck:
		check := *g.Check
		check.Args = slices.Clone(check.Args)
		return "", &Proposal{Path: path, SHA256: digest(data), Check: &check}, nil
	}
	return "", nil, errInput
}

// Apply executes one approved proposal beneath the opened TukTuk home.
func Apply(ctx context.Context, root *os.Root, g Grant, tool, input string, p Proposal) (string, error) {
	if !ValidProposal(tool, input, p) {
		return "", errProposal
	}
	if !g.Valid() || !slices.Contains(g.Tools, tool) || !slices.Contains(g.Files, p.Path) {
		return "", errNotGranted
	}
	if tool == runCheck && (g.Check.Path != p.Check.Path || g.Check.SHA256 != p.Check.SHA256 || !slices.Equal(g.Check.Args, p.Check.Args)) {
		return "", ErrStale
	}
	if tool != runCheck {
		select {
		case editSlot <- struct{}{}:
			defer func() { <-editSlot }()
		case <-ctx.Done():
			return "", errCanceled
		}
	}
	if ctx.Err() != nil {
		return "", errCanceled
	}
	s, err := openStage(root, g.ID)
	if err != nil {
		return "", err
	}
	defer s.root.Close()
	f, err := s.file(p.Path)
	if err != nil {
		return "", err
	}
	defer f.close()
	data, err := f.read(ctx, tool != runCheck)
	if err != nil {
		return "", err
	}
	if digest(data) != p.SHA256 {
		return "", ErrStale
	}
	if tool == runCheck {
		result, err := p.Check.Run(ctx, data)
		if err != nil {
			return "", errCheck
		}
		return string(resultPrefix(result, MaxResultBytes)), nil
	}
	at := 0
	switch tool {
	case editFile:
		at, err = editOffset(data, p.Old, p.New)
		if err != nil {
			return "", err
		}
	case edit:
		// Validate uniqueness against the entire file, not just the reviewed span.
		change, _ := parseChange(tool, input) // ValidProposal checked the input.
		start, end, text, err := change.span(data)
		if err != nil || string(data[start:end]) != p.Old || text != p.New {
			return "", errProposal
		}
		at = start
	case write:
		if string(data) != p.Old {
			return "", ErrStale
		}
	}
	if err := f.replace(ctx, data[:at], p.New, data[at+len(p.Old):]); err != nil {
		return "", err
	}
	if tool == write {
		return "write applied", nil
	}
	return "edit applied", nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func editOffset(data []byte, old, replacement string) (int, error) {
	at := bytes.Index(data, []byte(old))
	if at < 0 || bytes.Contains(data[at+1:], []byte(old)) {
		return 0, errMatch
	}
	if len(data)-len(old)+len(replacement) > maxFileBytes {
		return 0, errEditSize
	}
	return at, nil
}

func resultPrefix[S ~string | ~[]byte](s S, limit int) S {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

func appendResult(out *strings.Builder, s string) bool {
	prefix := resultPrefix(s, MaxResultBytes-out.Len())
	out.WriteString(prefix)
	return len(prefix) == len(s) && out.Len() < MaxResultBytes
}

func searchFiles(ctx context.Context, s stage, paths []string, needle []byte) (string, error) {
	var out strings.Builder
	for _, path := range paths {
		data, err := s.read(ctx, path, false)
		if err != nil {
			return "", err
		}
		line := 1
		for len(data) != 0 {
			at := bytes.Index(data, needle)
			if at < 0 {
				break
			}
			line += bytes.Count(data[:at], []byte{'\n'})
			start := bytes.LastIndexByte(data[:at], '\n') + 1
			end := len(data)
			if rel := bytes.IndexByte(data[at:], '\n'); rel >= 0 {
				end = at + rel
			}
			if !appendResult(&out, path+":"+strconv.Itoa(line)+": ") {
				return out.String(), nil
			}
			text := resultPrefix(data[start:end], MaxResultBytes-out.Len())
			out.Write(text)
			if len(text) != end-start || !appendResult(&out, "\n") {
				return out.String(), nil
			}
			if end == len(data) {
				break
			}
			data = data[end+1:]
			line++
		}
	}
	if out.Len() == 0 {
		return "no matches", nil
	}
	return out.String(), nil
}

func syntaxDiagnostics(path string, data []byte) string {
	files := token.NewFileSet()
	base := files.Base()
	_, err := parser.ParseFile(files, path, data, parser.SkipObjectResolution)
	if err == nil {
		return "no Go syntax errors"
	}
	var out strings.Builder
	for _, issue := range err.(scanner.ErrorList) {
		// Ignore //line overrides: report the actual staged file and position.
		pos := files.PositionFor(token.Pos(base+issue.Pos.Offset), false)
		if !appendResult(&out, pos.String()+": ") || !appendResult(&out, issue.Msg) || !appendResult(&out, "\n") {
			break
		}
	}
	return out.String()
}
