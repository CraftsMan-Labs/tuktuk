package model

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"tuktuk/internal/agent"
	"tuktuk/internal/home"
)

func writeGovernanceFixture(t *testing.T, root *os.Root, raw string) {
	t.Helper()
	if err := home.Atomic(root, configName, []byte(raw)); err != nil {
		t.Fatal(err)
	}
}

func TestGovernanceProviderPayloadByDestination(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root := testRoot(t)
	writeGovernanceFixture(t, root, `{"accounts":{
		"a":{"mode":"local","url":"http://127.0.0.1:1111/v1/","models":["demo","second"]},
		"b":{"mode":"local","url":"http://127.0.0.1:2222/v1","models":["demo"]},
		"c":{"mode":"local","url":"http://127.0.0.1:3333/v1","models":["demo","second"]},
		"d":{"mode":"local","url":"http://127.0.0.1:4444/v1","models":["demo"],"pii_patterns":["aba"]}},
		"governance":{"rules":{"sample":"aba","denied":"DENYaba","other":"[0-9][0-9]Z","overlap":"X[0-9][0-9]"},"models":{
		"a":{"url":"http://127.0.0.1:1111/v1","models":{
			"demo":{"sample":"allow","denied":"deny","other":"allow","overlap":"allow"},
			"second":{"sample":"redact","denied":"deny","other":"redact","overlap":"redact"}}},
		"b":{"url":"http://127.0.0.1:2222/v1","models":{"demo":{"sample":"deny","denied":"allow","other":"allow","overlap":"allow"}}},
		"c":{"url":"http://127.0.0.1:3333/v1","models":{"second":{"sample":"allow"}}},
		"d":{"url":"http://127.0.0.1:4444/v1","models":{"demo":{"sample":"redact","denied":"allow","other":"allow","overlap":"allow"}}}}}}`)
	var sent turnRequest
	var calls int
	var endpoint string
	s := service{transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		switch r.Method {
		case http.MethodGet:
			return wireResponse(http.StatusOK, `{"data":[{"id":"demo"},{"id":"second"}]}`)
		case http.MethodPost:
			endpoint = r.URL.Host
			if err := json.UnmarshalRead(r.Body, &sent); err != nil {
				t.Fatal(err)
			}
			return wireResponse(http.StatusOK, localTurn)
		default:
			t.Fatalf("unexpected method %s", r.Method)
			return nil, nil
		}
	})}
	accounts, err := s.list(t.Context(), root)
	if err != nil || len(accounts) != 4 {
		t.Fatalf("list: %v, %v", accounts, err)
	}
	for _, tc := range []struct {
		name              string
		account           int
		model, input      string
		want, destination string
		err               error
	}{
		{"allow for first model", 0, "demo", "Keep ababa", "Keep ababa", "127.0.0.1:1111", nil},
		{"redact overlapping starts and classes", 0, "second", "Keep ababa and X99Z here", "Keep [REDACTED] and [REDACTED] here", "127.0.0.1:1111", nil},
		{"deny original overlap before redacting", 0, "second", "DENYaba", "", "", ErrGovernanceBlocked},
		{"same model on other account denies", 1, "demo", "ababa", "", "", ErrGovernanceBlocked},
		{"other model not covered", 2, "demo", "unclassified", "", "", ErrGovernanceRequired},
		{"partial class policy", 2, "second", "unclassified", "", "", ErrGovernanceRequired},
		{"legacy denial wins over redaction", 3, "demo", "ababa", "", "", ErrSensitiveInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := accounts[tc.account]
			calls = 0
			out, err := s.infer(t.Context(), root, TextRequest{Account: a.Account, Model: tc.model, Prompt: tc.input, Binding: a.Binding})
			if tc.err != nil {
				if out.Text != "" || !errors.Is(err, tc.err) || calls != 0 || strings.Contains(err.Error(), tc.input) {
					t.Fatalf("blocked text: %q, %v, calls %d", out.Text, err, calls)
				}
				return
			}
			if err != nil || out.Text != " local greeting\n" || calls != 2 || endpoint != tc.destination || sent.Model != tc.model || sent.Store || sent.Stream ||
				sent.Input[0] != (turnInput{Role: "user", Content: tc.want}) {
				t.Fatalf("routed text: %q, %v, calls %d; %s %+v", out.Text, err, calls, endpoint, sent)
			}
		})
	}
}

func TestGovernanceAgentPayloadAndNestedHistory(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root := testRoot(t)
	writeGovernanceFixture(t, root, `{"accounts":{"lab":{"mode":"local","url":"http://127.0.0.1:1234/v1","models":["demo"],
		"workspaces":{"demo":{"id":"work","files":["doc.txt"],"tools":["edit_file","write","edit"]}}}},
		"governance":{"rules":{"private":"^first\nsecond$","denied":"^stop\nnow$","markup":"Turn 3 of 3"},"models":{
		"lab":{"url":"http://127.0.0.1:1234/v1","models":{"demo":{"private":"redact","denied":"deny","markup":"redact"}}}}}}`)
	var sent turnRequest
	calls := 0
	s := service{transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method == http.MethodGet {
			return wireResponse(http.StatusOK, localCatalog)
		}
		if err := json.UnmarshalRead(r.Body, &sent); err != nil {
			t.Fatal(err)
		}
		return wireResponse(http.StatusOK, localTurn)
	})}
	accounts, err := s.list(t.Context(), root)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("list: %v, %v", accounts, err)
	}
	const edit = `{"path":"doc.txt","old":"first\nsecond","new":"fixed"}`
	a := AgentContext{
		Goal: "first\nsecond", Tools: []string{"edit_file"}, Workspace: "work",
		History: []agent.Observation{{Tool: "edit_file", Input: edit, Result: "first\nsecond", Feedback: "first\nsecond"}},
		Protocol: agent.CurrentProtocol, Turn: 2, MaxTurns: 3,
	}
	infer := func() (TextOutput, error) {
		return s.infer(t.Context(), root, TextRequest{Account: "lab", Model: "demo", Binding: accounts[0].Binding, Agent: &a,
			Prompt: a.Protocol.TurnPrompt(a.Goal, a.Tools, a.History, a.Turn, a.MaxTurns)})
	}
	out, err := infer()
	want := a.Protocol.TurnPrompt(redactionMarker, a.Tools, []agent.Observation{{Tool: "edit_file", Input: redactionMarker, Result: redactionMarker, Feedback: redactionMarker}}, a.Turn, a.MaxTurns)
	if err != nil || out.Text == "" || sent.Input[0].Content != want || a.History[0].Input != edit {
		t.Fatalf("unexpected sanitized history payload: %q, %v; %q", out.Text, err, sent.Input[0].Content)
	}
	for _, tc := range []struct{ input, result, feedback string }{
		{`{"path":"doc.txt","old":"stop\nnow","new":"fixed"}`, "clean", ""},
		{edit, "stop\nnow", ""},
		{edit, "clean", "stop\nnow"},
	} {
		calls = 0
		a.History[0] = agent.Observation{Tool: "edit_file", Input: tc.input, Result: tc.result, Feedback: tc.feedback}
		if out, err := infer(); out.Text != "" || !errors.Is(err, ErrGovernanceBlocked) || calls != 0 || strings.Contains(err.Error(), "stop") {
			t.Fatalf("classified history escaped: %q, %v, calls %d", out.Text, err, calls)
		}
	}
	for _, tc := range []struct{ tool, input string }{
		{"write", `{"path":"doc.txt","content":"first\nsecond"}`},
		{"edit", `{"path":"doc.txt","edits":[{"oldText":"x","newText":"y"},{"oldText":"a","newText":"first\nsecond"}]}`},
	} {
		a.Tools = []string{tc.tool}
		a.History[0] = agent.Observation{Tool: tc.tool, Input: tc.input, Result: "not applied", Feedback: "revise"}
		if _, err := infer(); err != nil || !strings.Contains(sent.Input[0].Content, `"input":"`+redactionMarker+`"`) {
			t.Fatalf("nested %s input not redacted: %v", tc.tool, err)
		}
		calls = 0
		a.History[0].Input = strings.Replace(tc.input, `first\nsecond`, `stop\nnow`, 1)
		if _, err := infer(); !errors.Is(err, ErrGovernanceBlocked) || calls != 0 {
			t.Fatalf("nested %s input escaped: %v", tc.tool, err)
		}
	}
	a.Tools = []string{"edit_file"}
	a.History[0] = agent.Observation{Tool: "edit_file", Input: edit, Result: "clean"}
	a.History[0].Feedback = "clean"
	a.Turn = 3
	if _, err := infer(); !errors.Is(err, ErrGovernanceBlocked) || calls != 0 {
		t.Fatalf("classified protocol instructions were rewritten: %v, calls %d", err, calls)
	}
}

func TestGovernanceRejectsNewMatchAfterRedaction(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root := testRoot(t)
	for _, legacy := range []bool{false, true} {
		pii, want := ``, ErrGovernanceBlocked
		if legacy {
			pii, want = `,"pii_patterns":["X\\[REDACTED\\]Y"]`, ErrSensitiveInput
		}
		writeGovernanceFixture(t, root, fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":"http://127.0.0.1:1234","models":["demo"]%s}},
			"governance":{"rules":{"remove":"secret","new":"X\\[REDACTED\\]Y"},"models":{"lab":{"url":"http://127.0.0.1:1234","models":{"demo":{"remove":"redact","new":"deny"}}}}}}`, pii))
		s := service{transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("final assembled prompt was sent without reinspection")
			return nil, nil
		})}
		if _, err := s.infer(t.Context(), root, TextRequest{Account: "lab", Model: "demo", Binding: strings.Repeat("a", 64), Prompt: "XsecretY"}); !errors.Is(err, want) {
			t.Fatalf("new classification after redaction: %v", err)
		}
	}
}

func TestGovernanceReloadAndPinnedEndpoint(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root := testRoot(t)
	writePolicy := func(endpoint, disposition string) {
		t.Helper()
		writeGovernanceFixture(t, root, fmt.Sprintf(`{"accounts":{"lab":{"mode":"local","url":%q,"models":["demo"]}},
			"governance":{"rules":{"sample":"secret"},"models":{"lab":{"url":"http://127.0.0.1:1234/v1","models":{"demo":{"sample":%q}}}}}}`, endpoint, disposition))
	}
	const endpoint = "http://127.0.0.1:1234/v1"
	writePolicy(endpoint, "allow")
	calls := 0
	s := service{transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet {
			t.Fatal("stale destination policy dispatched a turn")
		}
		calls++
		if calls == 2 {
			writePolicy(endpoint, "redact")
		}
		return wireResponse(http.StatusOK, localCatalog)
	})}
	accounts, err := s.list(t.Context(), root)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("list: %v, %v", accounts, err)
	}
	input := TextRequest{Account: "lab", Model: "demo", Prompt: "secret", Binding: accounts[0].Binding}
	if _, err := s.infer(t.Context(), root, input); !errors.Is(err, ErrBinding) {
		t.Fatalf("policy changed during catalog request: %v", err)
	}
	if _, err := s.infer(t.Context(), root, input); !errors.Is(err, ErrBinding) {
		t.Fatalf("old binding after route policy change: %v", err)
	}
	writePolicy("http://127.0.0.1:5678/v1", "allow")
	accounts, err = s.list(t.Context(), root)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("new list: %v, %v", accounts, err)
	}
	input.Binding = accounts[0].Binding
	calls = 0
	if _, err := s.infer(t.Context(), root, input); !errors.Is(err, ErrGovernanceRequired) || calls != 0 {
		t.Fatalf("policy followed alias to unpinned endpoint: %v, calls %d", err, calls)
	}
}

func TestGovernanceEffectChecksExactApprovedBytes(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	root := testRoot(t)
	const url = "http://127.0.0.1:1234/write"
	if err := CheckEffect(root, "post", url, []byte(`{"secret":"value"}`)); err != nil {
		t.Fatalf("absent config changed effect behavior: %v", err)
	}
	writeGovernanceFixture(t, root, `{"governance":{"rules":{"name":"^secret$","code":"^98765$","wire":"\"raw\":true"},"effects":{
		"post":{"http://127.0.0.1:1234/write":{"name":"allow","code":"deny"}}}}}`)
	for _, tc := range []struct {
		action, endpoint, body string
		blocked                bool
	}{
		{"post", url, `{"outer":[{"\u0073ecret":"ok"}]}`, false},
		{"post", url + "/", `{"outer":[{"\u0073ecret":"ok"}]}`, true},
		{"other", url, `{"note":["\u0073ecret"]}`, true},
		{"post", url, `{"count":98765}`, true},
		{"post", url, `{"raw":true}`, true},
		{"other", url, `{"note":"unclassified"}`, false},
		{"post", url, `{"note":`, true},
		{"post", url, `{"note":"ok"}invalid`, true},
		{"post", url, `{"note":"ok"}{}`, true},
	} {
		body := []byte(tc.body)
		err := CheckEffect(root, tc.action, tc.endpoint, body)
		if (tc.blocked && !errors.Is(err, ErrGovernanceBlocked)) || (!tc.blocked && err != nil) || !bytes.Equal(body, []byte(tc.body)) {
			t.Errorf("approved effect %q: %q, %v", tc.body, body, err)
		}
	}
}

func TestGovernanceInvalidConfigurationRemainsPrivate(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "connected")
	for _, governance := range []string{
		`null`, `{"rules":{}}`, `{"rules":{"name":"private-fixture["}}`,
		`{"rules":{"name":"\\b"}}`, `{"rules":{"name":"private-fixture|^"}}`,
		`{"rules":{"name":"(?:private-fixture){1000}"}}`, `{"rules":{"name":"` + strings.Repeat("x", 513) + `"}}`,
		`{"rules":{"name":"x","name":"private-fixture"}}`, `{"rules":{"bad key":"private-fixture"}}`,
		`{"rules":{"name":"x"},"models":{"missing":{"url":"http://127.0.0.1:1234","models":{"demo":{"name":"allow"}}}}}`,
		`{"rules":{"name":"x"},"effects":{"post":{"http://127.0.0.1:1234/write":{"name":"redact"}}}}`,
	} {
		root := testRoot(t)
		writeGovernanceFixture(t, root, `{"governance":`+governance+`}`)
		if err := CheckEffect(root, "post", "http://127.0.0.1:1234/write", []byte(`{"key":"value"}`)); !errors.Is(err, ErrConfig) || strings.Contains(err.Error(), "private-fixture") {
			t.Errorf("malformed rules %q produced %v", governance, err)
		}
	}
}

func TestOverlappingSpansAgainstPinnedRegexpMatches(t *testing.T) {
	for _, test := range []struct{ expression, text string }{
		{`aba`, "ababa aba"}, {`a|ababa`, "ababa aa"}, {`a.*?b`, "a b a b"},
		{`^aba|aba$`, "ababa"}, {`(?m)^ab|ba$`, "ababa\naba\naba"}, {`\baba\b|ab`, "aba ababa ab"},
		{`(?i:é.é)|\p{Greek}+`, "ÉαéAÉ αβ"}, {`[[:digit:]]{1,3}`, "75 9248 0"}, {`[界é]+x?`, "é界x界é"},
		{`\Afirst$|\n.+|end\z`, "first\nend\nend"}, {`^x|\Baba\B`, "xababax"},
	} {
		t.Run(test.expression, func(t *testing.T) {
			parsed, err := syntax.Parse(test.expression, syntax.Perl)
			if err != nil {
				t.Fatal(err)
			}
			program, err := syntax.Compile(parsed.Simplify())
			if err != nil {
				t.Fatal(err)
			}
			// Pin both ends of each candidate in the original input; testing
			// a substring in isolation gives incorrect anchor/word boundaries.
			positions := []int{}
			for i := range test.text {
				positions = append(positions, i)
			}
			positions = append(positions, len(test.text))
			var want []textSpan
			for i, start := range positions {
				for _, end := range positions[i+1:] {
					pattern := regexp.MustCompile(fmt.Sprintf(`\A(?s:.{%d})(?:%s)(?s:.{%d})\z`, i, test.expression, utf8.RuneCountInString(test.text[end:])))
					if pattern.MatchString(test.text) {
						want = mergeSpan(want, textSpan{start, end})
					}
				}
			}
			if got := overlappingSpans(program, test.text); !slices.Equal(got, want) {
				t.Fatalf("matched %v, want %v over %q", got, want, test.text)
			}
		})
	}
}
