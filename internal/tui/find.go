package tui

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type findRequest struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Scope string `json:"scope"`
}

type findPanel struct {
	target     findRequest
	chatScroll int
}

// Distinguish bad /find syntax from ordinary chat; only an entire command
// with one literal name is a proposal when parsing an assistant reply.
func parseFindCommand(text string) (findRequest, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(text), "/find")
	args := strings.TrimLeftFunc(rest, unicode.IsSpace)
	if !ok || rest != "" && rest == args {
		return findRequest{}, false
	}
	if strings.ContainsAny(text, "\r\n") {
		return findRequest{}, true
	}
	first, name := args, ""
	if i := strings.IndexFunc(args, unicode.IsSpace); i >= 0 {
		first, name = args[:i], strings.TrimLeftFunc(args[i:], unicode.IsSpace)
	}
	switch first {
	case "folder", "file", "any":
		return findRequest{Kind: first, Name: findBasename(name)}, true
	default:
		return findRequest{Kind: "any", Name: findBasename(args)}, true
	}
}

var findSentence = regexp.MustCompile(`(?i)^(find|fund)[ \t]+(?:(?:the|a|an)[ \t]+)?(folder|file)[ \t]+(?:(called|named)[ \t]+)?("[^"\r\n]+"|[^ \t"\r\n?]+)(?:[ \t]+(?:in|on)[ \t]+(?:(?:this|the|my)[ \t]+)?(?:machine|computer|home(?:[ \t]+(?:directory|folder))?))?\??$`)

func parseFindSentence(text string) findRequest {
	if strings.ContainsAny(text, "\r\n") {
		return findRequest{}
	}
	m := findSentence.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return findRequest{}
	}
	kind := strings.ToLower(m[2])
	if strings.EqualFold(m[1], "fund") && kind != "folder" {
		return findRequest{}
	}
	if m[3] == "" {
		switch strings.ToLower(m[4]) {
		case "called", "named", "in", "on":
			return findRequest{}
		}
	}
	return findRequest{Kind: kind, Name: findBasename(m[4])}
}

func findBasename(name string) string {
	if len(name) >= 2 && name[0] == '"' && name[len(name)-1] == '"' {
		name = name[1 : len(name)-1]
	} else if strings.ContainsRune(name, '"') || strings.IndexFunc(name, unicode.IsSpace) >= 0 {
		return ""
	}
	if name == "" || name == "." || name == ".." || len(name) > 255 || !utf8.ValidString(name) ||
		strings.ContainsRune(name, '/') || strings.TrimSpace(name) != name || strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return ""
	}
	return name
}

func (a *console) openFind(target findRequest) {
	a.find = findPanel{target: target, chatScroll: a.scroll}
	a.overlay("find-review")
	a.lines = []string{
		"Kind: " + target.Kind,
		"Name: " + quote(target.Name),
		"",
		"Home: search the server user's home directory.",
		"Machine: search / except /proc /sys /dev /run.",
		"Search respects filesystem permissions.",
		"Read-only. Nothing is sent to the model.",
	}
	a.rebuild()
}

func (a *console) findKey(k key) {
	if k.name == "esc" {
		scroll := a.find.chatScroll
		a.find = findPanel{}
		a.overlay("")
		a.scroll = scroll
		a.transcript()
		return
	}
	if a.layer == "find-review" {
		scope := a.input
		if a.typedApproval(k, "home", "machine") {
			target := a.find.target
			target.Scope = scope
			a.overlay("find-results")
			a.load(query{kind: "find", find: target})
		}
	} else if !a.busy() {
		a.move(k.name)
	}
}

func (a *console) findResult(u update) {
	if u.err != nil {
		a.lines = []string{u.err.Error()}
	} else {
		a.lines = strings.Split(u.findText, "\n")
	}
	a.rebuild()
}

func (s api) findPaths(ctx context.Context, req findRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	res, err := s.openPath(ctx, "ui/find", []byte(encoded(req)), false, "")
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", errors.New("Path search timed out")
		}
		return "", err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		var reply struct {
			Text string `json:"text"`
		}
		reader := io.LimitedReader{R: res.Body, N: 64 << 10}
		if json.UnmarshalRead(&reader, &reply) != nil || reader.N == 0 || reply.Text == "" {
			return "", errors.New("Invalid path search reply")
		}
		return reply.Text, nil
	case http.StatusUnauthorized:
		return "", errors.New("Path search requires the server login code")
	case http.StatusForbidden:
		return "", errors.New("Path search is not allowed by server policy")
	case http.StatusTooManyRequests:
		return "", errors.New("A path search is already running on the server")
	default:
		return "", fmt.Errorf("Path search failed (HTTP %d)", res.StatusCode)
	}
}
