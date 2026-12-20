package main

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

type issue struct {
	Number      uint64          `json:"number"`
	Title       string          `json:"title"`
	Body        string          `json:"body"`
	State       string          `json:"state"`
	PullRequest *jsontext.Value `json:"pull_request"`
	User        struct {
		ID   uint64 `json:"id"`
		Type string `json:"type"`
	} `json:"user"`
}

func count(in io.Reader, out io.Writer, catalog []string) error {
	type submission struct {
		number uint64
		closed bool
		report report
	}
	latest := make(map[uint64]submission)
	if err := scanIssuePages(in, func(i issue) {
		if i.Number == 0 || i.Title != issueTitle || i.PullRequest != nil ||
			i.User.ID == 0 || i.User.Type != "User" || (i.State != "open" && i.State != "closed") {
			return
		}
		closed := i.State == "closed"
		previous := latest[i.User.ID]
		// A repeated issue can appear on more than one page; prefer its withdrawal.
		if i.Number < previous.number || (i.Number == previous.number && (!closed || previous.closed)) {
			return
		}
		r, valid := parseReport(i.Body)
		if !valid {
			return
		}
		if closed {
			r = report{}
		}
		latest[i.User.ID] = submission{i.Number, closed, r}
	}); err != nil {
		return err
	}

	accounts := 0
	counts := make([]struct{ installed, enabled int }, len(catalog))
	for _, s := range latest {
		if s.closed {
			continue
		}
		accounts++
		for _, id := range s.report.installed {
			if index, known := slices.BinarySearch(catalog, id); known {
				counts[index].installed++
			}
		}
		for _, id := range s.report.enabled {
			if index, known := slices.BinarySearch(catalog, id); known {
				counts[index].enabled++
			}
		}
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Self-reported GitHub accounts (open reports): %d\n", accounts)
	text.WriteString("Built-in plugin\tInstalled\tEnabled\n")
	for i, id := range catalog {
		fmt.Fprintf(&text, "%s\t%d\t%d\n", id, counts[i].installed, counts[i].enabled)
	}
	_, err := io.WriteString(out, text.String())
	return err
}

func scanIssuePages(in io.Reader, visit func(issue)) error {
	// Frame complete records before decoding fields so one malformed record does
	// not abort the stream. The typed decoder still rejects duplicate keys.
	d := jsontext.NewDecoder(in, jsontext.AllowDuplicateNames(true))
	invalid := errors.New("expected a JSON array of issue pages from gh api --paginate --slurp")
	readArrayStart := func() bool {
		t, err := d.ReadToken()
		return err == nil && t.Kind() == '['
	}
	if !readArrayStart() {
		return invalid
	}
	for d.PeekKind() != ']' {
		if !readArrayStart() {
			return invalid
		}
		for d.PeekKind() != ']' {
			raw, err := d.ReadValue()
			if err != nil {
				return invalid
			}
			var i issue
			if json.Unmarshal(raw, &i) == nil {
				visit(i)
			}
		}
		if _, err := d.ReadToken(); err != nil {
			return invalid
		}
	}
	if _, err := d.ReadToken(); err != nil {
		return invalid
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return invalid
	}
	return nil
}
