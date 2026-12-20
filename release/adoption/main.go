// Command adoption previews voluntary TukTuk reports and counts reports supplied on stdin.
package main

import (
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"

	"tuktuk/internal/builtin"
)

const newIssueURL = "https://github.com/CraftsMan-Labs/tuktuk/issues/new"

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, in io.Reader, out io.Writer) error {
	if len(args) != 1 || (args[0] != "preview" && args[0] != "count") {
		return errors.New("usage: go run ./release/adoption {preview|count}")
	}
	items := (&builtin.Manager{}).List()
	catalog := make([]string, 0, len(items))
	for _, item := range items {
		catalog = append(catalog, item.ID)
	}
	slices.Sort(catalog)
	if args[0] == "preview" {
		return preview(in, out, catalog)
	}
	return count(in, out, catalog)
}

func preview(in io.Reader, out io.Writer, catalog []string) error {
	type pluginState struct {
		ID        string `json:"id"`
		Installed *bool  `json:"installed"`
		Enabled   *bool  `json:"enabled"`
	}
	var states []pluginState
	if err := json.UnmarshalRead(in, &states); err != nil || states == nil {
		return errors.New("expected a JSON array from tuktuk plugin list")
	}
	slices.SortFunc(states, func(a, b pluginState) int {
		return strings.Compare(a.ID, b.ID)
	})
	var r report
	for i, state := range states {
		index, known := slices.BinarySearch(catalog, state.ID)
		if !known {
			continue
		}
		if state.Installed == nil || state.Enabled == nil || (*state.Enabled && !*state.Installed) ||
			(i > 0 && states[i-1].ID == state.ID) {
			return errors.New("invalid or duplicate built-in plugin state")
		}
		if *state.Installed {
			r.installed = append(r.installed, catalog[index])
		}
		if *state.Enabled {
			r.enabled = append(r.enabled, catalog[index])
		}
	}
	body := r.body()
	query := url.Values{"title": {issueTitle}, "body": {body}}
	_, err := fmt.Fprintf(out, "Public GitHub issue preview (built-in plugins only)\n\n%s\n\n%s\n\nReview and submit manually if you choose:\n%s?%s\n",
		issueTitle, body, newIssueURL, query.Encode())
	return err
}
