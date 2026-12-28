package workspace

import (
	"bytes"
	"cmp"
	"encoding/json/v2"
	"slices"
	"strings"
	"unicode/utf8"
)

// A change is translated to one exact replacement for the existing review,
// journal and atomic apply path. The model never supplies the review snapshot.
type changeInput struct {
	path    string
	content *string
	edits   []replacement
}

type replacement struct {
	Old string  `json:"oldText"`
	New *string `json:"newText"`
}

func parseChange(tool, input string) (changeInput, bool) {
	if len(input) > maxInputBytes {
		return changeInput{}, false
	}
	switch tool {
	case write:
		var v struct {
			Path    string  `json:"path"`
			Content *string `json:"content"`
		}
		if json.Unmarshal([]byte(input), &v, json.RejectUnknownMembers(true)) != nil || !validPath(v.Path) || v.Content == nil || !textControlsOK(*v.Content) {
			return changeInput{}, false
		}
		return changeInput{path: v.Path, content: v.Content}, true
	case edit:
		var v struct {
			Path  string        `json:"path"`
			Edits []replacement `json:"edits"`
		}
		if json.Unmarshal([]byte(input), &v, json.RejectUnknownMembers(true)) != nil || !validPath(v.Path) || len(v.Edits) == 0 {
			return changeInput{}, false
		}
		for _, e := range v.Edits {
			if e.Old == "" || e.New == nil || e.Old == *e.New || !textControlsOK(e.Old) || !textControlsOK(*e.New) {
				return changeInput{}, false
			}
		}
		return changeInput{path: v.Path, edits: v.Edits}, true
	}
	return changeInput{}, false
}

// ChangeFields exposes decoded string values for inspection before model egress.
func ChangeFields(tool, input string) ([]string, bool) {
	if tool == editFile {
		path, old, newText, ok := EditFields(input)
		return []string{path, old, newText}, ok
	}
	c, ok := parseChange(tool, input)
	if !ok {
		return nil, false
	}
	if c.content != nil {
		return []string{c.path, *c.content}, true
	}
	fields := make([]string, 1, 1+2*len(c.edits))
	fields[0] = c.path
	for _, e := range c.edits {
		fields = append(fields, e.Old, *e.New)
	}
	return fields, true
}

// Match every edit against the original, not the preceding replacements.
// Keep the complete changed span visible, including any unchanged text between
// matches. Reject a change rather than truncate the evidence for approval.
func (c changeInput) span(data []byte) (int, int, string, error) {
	if c.content != nil {
		if len(data) > MaxResultBytes {
			return 0, 0, "", errEditSize
		}
		if bytes.Equal(data, []byte(*c.content)) {
			return 0, 0, "", errMatch
		}
		return 0, len(data), *c.content, nil
	}
	type match struct {
		start, end int
		text       string
	}
	matches := make([]match, len(c.edits))
	delta := 0
	for i, e := range c.edits {
		at := bytes.Index(data, []byte(e.Old))
		if at < 0 || bytes.Contains(data[at+1:], []byte(e.Old)) {
			return 0, 0, "", errMatch
		}
		matches[i] = match{at, at + len(e.Old), *e.New}
		delta += len(*e.New) - len(e.Old)
	}
	slices.SortFunc(matches, func(a, b match) int { return cmp.Compare(a.start, b.start) })
	start, end := matches[0].start, matches[len(matches)-1].end
	if end-start > MaxResultBytes || end-start+delta > MaxResultBytes || len(data)+delta > maxFileBytes {
		return 0, 0, "", errEditSize
	}
	var out strings.Builder
	pos := start
	for _, m := range matches {
		if m.start < pos {
			return 0, 0, "", errMatch
		}
		out.Write(data[pos:m.start])
		out.WriteString(m.text)
		pos = m.end
	}
	if bytes.Equal(data[start:end], []byte(out.String())) {
		return 0, 0, "", errMatch
	}
	return start, end, out.String(), nil
}

func validChange(tool, input string, p Proposal) bool {
	c, ok := parseChange(tool, input)
	if !ok || c.path != p.Path || p.Check != nil || len(p.Old) > MaxResultBytes || !utf8.ValidString(p.Old) || !textControlsOK(p.Old) {
		return false
	}
	data := []byte(p.Old)
	if p.WholeFile && digest(data) != p.SHA256 {
		return false
	}
	start, end, text, err := c.span(data)
	return err == nil && start == 0 && end == len(data) && p.New == text
}
