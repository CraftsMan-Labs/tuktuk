package main

import (
	"net/url"
	"strings"
	"testing"
)

func TestPreviewIncludesOnlyTrustedPluginStates(t *testing.T) {
	const input = `[
		{"id":"memory","installed":true,"enabled":true,"description":"private-memory-description"},
		{"id":"git","installed":false,"enabled":false},
		{"id":"private-plugin","installed":true,"enabled":true,"name":"private-plugin-name"},
		{"id":"files","installed":true,"enabled":false,"path":"/private/workspace","title":"private-files-title"}
	]`
	const wantBody = "TukTuk adoption v1\nInstalled: files,memory\nEnabled: memory"
	var out strings.Builder
	if err := run([]string{"preview"}, strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if strings.Contains(text, "private") || !strings.Contains(text, "\n\n"+wantBody+"\n\n") {
		t.Fatalf("wrong public preview: %s", text)
	}
	_, link, _ := strings.Cut(strings.TrimSuffix(text, "\n"), "\nReview and submit manually if you choose:\n")
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	if u.Scheme != "https" || u.Host != "github.com" || u.Path != "/CraftsMan-Labs/tuktuk/issues/new" ||
		query.Get("title") != "TukTuk installation report" || query.Get("body") != wantBody || len(query) != 2 {
		t.Fatalf("wrong prefilled issue URL: %s", link)
	}
}

func TestPreviewRejectsInvalidStatesWithoutEchoingInput(t *testing.T) {
	for name, input := range map[string]string{
		"duplicate":       `[{"id":"files","installed":true,"enabled":true},{"id":"files","installed":true,"enabled":false}]`,
		"invalid subset":  `[{"id":"files","installed":false,"enabled":true}]`,
		"missing status":  `[{"id":"files","installed":true}]`,
		"malformed input": `{"private-field":"/private/path"}`,
		"extra value":     `[] [{"id":"private-plugin"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			var out strings.Builder
			err := run([]string{"preview"}, strings.NewReader(input), &out)
			if err == nil || strings.Contains(err.Error(), "private") || out.Len() != 0 {
				t.Fatalf("invalid input should produce only a generic error; got output %q and error %v", out.String(), err)
			}
		})
	}
}

func TestCountFiltersMalformedAndNonReportIssues(t *testing.T) {
	const input = `[[
		{"number":1,"title":"TukTuk installation report","body":"TukTuk adoption v1\r\nInstalled: files,future-plugin,memory\r\nEnabled: files,future-plugin\r\n","state":"open","user":{"id":101,"login":"private-login","type":"User"}},
		{"number":2,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files\nEnabled: future-plugin","state":"open","user":{"id":102,"type":"User"}},
		{"number":3,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files,files\nEnabled: files","state":"open","user":{"id":103,"type":"User"}},
		{"number":4,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files\nEnabled: files\n/private/path","state":"open","user":{"id":104,"type":"User"}},
		{"number":5,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files\nEnabled: files","state":"open","user":{"id":105,"type":"Bot"}},
		{"number":6,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files\nEnabled: files","state":"open","user":{"id":106,"type":"User"},"pull_request":{}},
		{"number":7,"title":"Unrelated issue","body":"TukTuk adoption v1\nInstalled: files\nEnabled: files","state":"open","user":{"id":107,"type":"User"}},
		{"number":"8","title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files\nEnabled: files","state":"open","user":{"id":108,"type":"User"}},
		{"number":9,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files\nEnabled: files","state":"closed","state":"open","user":{"id":109,"type":"User"}},
		null
	]]`
	var out strings.Builder
	if err := run([]string{"count"}, strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"Self-reported GitHub accounts (open reports): 1\n", "\nfiles\t1\t1\n", "\nmemory\t1\t0\n", "\ngit\t0\t0\n"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in count output:\n%s", want, text)
		}
	}
	for _, private := range []string{"future-plugin", "private-login", "/private/path", "101"} {
		if strings.Contains(text, private) {
			t.Fatalf("count exposed %q in:\n%s", private, text)
		}
	}
}

func TestCountSelectsNewestValidIssueAndHonorsWithdrawal(t *testing.T) {
	const input = `[[
		{"number":30,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files\nEnabled: files","state":"closed","user":{"id":101,"type":"User"}},
		{"number":40,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files\nEnabled: files","state":"open","user":{"id":102,"type":"User"}},
		{"number":60,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files\nEnabled: files","state":"open","user":{"id":103,"type":"User"}},
		{"number":81,"title":"TukTuk installation report","body":"not a report","state":"closed","user":{"id":104,"type":"User"}}
	],[
		{"number":20,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files\nEnabled: files","state":"open","user":{"id":101,"type":"User"}},
		{"number":39,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files\nEnabled: files","state":"closed","user":{"id":102,"type":"User"}},
		{"number":40,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files\nEnabled: files","state":"open","user":{"id":102,"type":"User"}},
		{"number":60,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files\nEnabled: files","state":"closed","user":{"id":103,"type":"User"}},
		{"number":80,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: files\nEnabled: -","state":"open","user":{"id":104,"type":"User"}},
		{"number":10,"title":"TukTuk installation report","body":"TukTuk adoption v1\nInstalled: -\nEnabled: -","state":"open","user":{"id":105,"type":"User"}}
	]]`
	var out strings.Builder
	if err := run([]string{"count"}, strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "Self-reported GitHub accounts (open reports): 3\n") || !strings.Contains(text, "\nfiles\t2\t1\n") {
		t.Fatalf("wrong current aggregates:\n%s", text)
	}
}

func TestCountRejectsInvalidSlurpInputWithoutPartialCounts(t *testing.T) {
	for _, input := range []string{`[{}]`, `[null]`, `[[{}]`, `[] []`} {
		t.Run(input, func(t *testing.T) {
			var out strings.Builder
			if err := run([]string{"count"}, strings.NewReader(input), &out); err == nil || out.Len() != 0 {
				t.Fatalf("invalid pages produced output %q and error %v", out.String(), err)
			}
		})
	}
}
