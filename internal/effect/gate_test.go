package effect_test

import (
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"tuktuk/internal/effect"
)

const reviewOnly = `{"version":"v1","allowEdit":false,"hooks":[{"type":"review"}]}`

func parseGate(t *testing.T, data string) effect.Gate {
	t.Helper()
	var g effect.Gate
	if err := json.Unmarshal([]byte(data), &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestLoadGrantsWithGates(t *testing.T) {
	root, file := testRoot(t)
	withGate := strings.Replace(validConfig, `"ttlSeconds":300`, `"ttlSeconds":300,"gate":`+reviewOnly, 1)
	if err := os.WriteFile(file, []byte(withGate), 0600); err != nil {
		t.Fatal(err)
	}
	targets, gates, err := effect.LoadGrants(root)
	if err != nil {
		t.Fatal(err)
	}
	want := effect.Target{URL: "http://127.1.2.3:9901/v1/notify/", Strategy: "idempotent", TTLSeconds: 300}
	if targets["notify"] != want || targets["inspect"].Strategy != "verify" || len(gates) != 1 || !gates["notify"].Valid() || gates["notify"].AllowEdit {
		t.Fatalf("targets = %+v; gates = %+v", targets, gates)
	}
	if legacy, err := effect.Load(root); err != nil || legacy["notify"] != want {
		t.Fatalf("legacy loader = %v, %v", legacy, err)
	}
	badTarget := strings.Replace(withGate, "127.1.2.3", "192.0.2.1", 1)
	if err := os.WriteFile(file, []byte(badTarget), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := effect.LoadGrants(root); err == nil {
		t.Fatal("gate bypassed target validation")
	}
}

func TestGateRejectsMalformedSchema(t *testing.T) {
	for name, gate := range map[string]string{
		"null gate":             `null`,
		"bad version":           strings.Replace(reviewOnly, `"v1"`, `"v/1"`, 1),
		"omitted edit flag":     strings.Replace(reviewOnly, `"allowEdit":false,`, ``, 1),
		"null edit flag":        strings.Replace(reviewOnly, `false`, `null`, 1),
		"non-boolean edit flag": strings.Replace(reviewOnly, `false`, `"false"`, 1),
		"duplicate edit flag":   strings.Replace(reviewOnly, `false`, `false,"allowEdit":true`, 1),
		"unknown gate member":   strings.Replace(reviewOnly, `false`, `false,"other":null`, 1),
		"null hook":             withHooks(`null`),
		"no hooks":              withHooks(``),
		"no review":             withHooks(`{"type":"set","field":"x","value":1}`),
		"duplicate review":      withHooks(`{"type":"review"},{"type":"review"}`),
		"early review":          withHooks(`{"type":"review"},{"type":"set","field":"x","value":1}`),
		"too many hooks":        withHooks(strings.Repeat(`{"type":"set","field":"x","value":1},`, 16) + `{"type":"review"}`),
		"unknown hook":          beforeReview(`{"type":"execute"}`),
		"bad field ID":          beforeReview(`{"type":"set","field":"x.y","value":1}`),
		"missing field":         beforeReview(`{"type":"set","value":1}`),
		"null field":            beforeReview(`{"type":"set","field":null,"value":1}`),
		"missing value":         beforeReview(`{"type":"set","field":"x"}`),
		"non-scalar value":      beforeReview(`{"type":"set","field":"x","value":[]}`),
		"irrelevant equals":     beforeReview(`{"type":"set","field":"x","value":1,"equals":null}`),
		"missing equals":        beforeReview(`{"type":"denyIf","field":"x"}`),
		"non-scalar equals":     beforeReview(`{"type":"denyIf","field":"x","equals":{}}`),
		"irrelevant value":      beforeReview(`{"type":"denyIf","field":"x","equals":1,"value":null}`),
		"duplicate operand":     beforeReview(`{"type":"set","field":"x","value":1,"val\u0075e":2}`),
		"irrelevant field":      withHooks(`{"type":"review","field":null}`),
		"irrelevant field ID":   withHooks(`{"type":"review","field":"x"}`),
		"unknown hook member":   withHooks(`{"type":"review","other":false}`),
	} {
		t.Run(name, func(t *testing.T) {
			var replay effect.Gate
			if err := json.Unmarshal([]byte(gate), &replay); err == nil {
				t.Fatal("journal decoder accepted invalid gate")
			}
			root, file := testRoot(t)
			data := strings.Replace(validConfig, `"ttlSeconds":300`, `"ttlSeconds":300,"gate":`+gate, 1)
			if err := os.WriteFile(file, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := effect.LoadGrants(root); err == nil {
				t.Fatal("grants accepted invalid gate")
			}
		})
	}
}

func withHooks(hooks string) string {
	return `{"version":"v1","allowEdit":true,"hooks":[` + hooks + `]}`
}

func beforeReview(hooks string) string {
	return withHooks(hooks + `,{"type":"review"}`)
}

func TestGateDigestBindsPolicyAcrossReplay(t *testing.T) {
	original := beforeReview(`{"type":"set","field":"priority","value":9007199254740993.00},{"type":"denyIf","field":"blocked","equals":null}`)
	g := parseGate(t, original)
	canonical := `{"allowEdit":true,"hooks":[{"field":"priority","type":"set","value":9007199254740993.00},{"equals":null,"field":"blocked","type":"denyIf"},{"type":"review"}],"version":"v1"}`
	if got, want := g.Digest(), fmt.Sprintf("%x", sha256.Sum256([]byte(canonical))); got != want {
		t.Fatalf("digest = %s; want %s", got, want)
	}
	encoded, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	replayed := parseGate(t, string(encoded))
	reordered := parseGate(t, strings.Replace(canonical, `"priority"`, `"\u0070riority"`, 1))
	if replayed.Digest() != g.Digest() || reordered.Digest() != g.Digest() {
		t.Fatal("serialization or harmless syntax changes altered the policy binding")
	}
	if _, err := replayed.Apply(jsontext.Value(`{"blocked":null}`)); !errors.Is(err, effect.ErrDenied) {
		t.Fatalf("replayed denyIf null: %v", err)
	}
	for _, changed := range []string{
		strings.Replace(original, `"v1"`, `"v2"`, 1),
		strings.Replace(original, `true`, `false`, 1),
		strings.Replace(original, `9007199254740993`, `9007199254740992`, 1),
		strings.Replace(original, `null`, `false`, 1),
		beforeReview(`{"type":"denyIf","field":"blocked","equals":null},{"type":"set","field":"priority","value":9007199254740993.00}`),
	} {
		if parseGate(t, changed).Digest() == g.Digest() {
			t.Fatalf("policy change preserved digest: %s", changed)
		}
	}
}

func TestGateApplyOrderAndExactProposal(t *testing.T) {
	setBlocked := `{"type":"set","field":"blocked","value":true}`
	denyBlocked := `{"type":"denyIf","field":"blocked","equals":true}`
	input := ` {"z": {"two":1e+999,"one":9007199254740993},"blocked":false,"queue":"override" } `
	if _, err := parseGate(t, beforeReview(setBlocked+","+denyBlocked)).Apply(jsontext.Value(input)); !errors.Is(err, effect.ErrDenied) {
		t.Fatalf("denyIf did not see the preceding set: %v", err)
	}
	g := parseGate(t, beforeReview(denyBlocked+","+setBlocked+`,{"type":"set","field":"queue","value":"support"},{"type":"set","field":"cleared","value":null}`))
	body := jsontext.Value(input)
	got, err := g.Apply(body)
	want := `{"blocked":true,"cleared":null,"queue":"support","z":{"one":9007199254740993,"two":1e+999}}`
	if err != nil || string(got) != want || string(body) != input {
		t.Fatalf("proposal = %s, %v; input = %s", got, err, body)
	}
	got, err = g.Apply(jsontext.Value(`{"queue":null}`))
	if err != nil || string(got) != `{"blocked":true,"cleared":null,"queue":"support"}` {
		t.Fatalf("replacement removed a mandatory set: %s, %v", got, err)
	}
}

func TestGateDenyIfComparesExactScalars(t *testing.T) {
	for _, tc := range []struct {
		operand string
		body    string
		denied  bool
	}{
		{`9007199254740993`, `{"x":9007199254740992.0}`, false},
		{`9007199254740993`, `{"x":900719925474099300e-2}`, true},
		{`1e100000000000000000000000000000000000000`, `{"x":10e99999999999999999999999999999999999999}`, true},
		{`-0`, `{"x":0e999}`, true},
		{`1`, `{"x":"1"}`, false},
		{`"support"`, `{"x":"\u0073upport"}`, true},
		{`null`, `{"x":null}`, true},
		{`null`, `{}`, false},
		{`null`, `{"x":{}}`, false},
		{`true`, `{"x":false}`, false},
	} {
		t.Run(tc.operand+tc.body, func(t *testing.T) {
			g := parseGate(t, beforeReview(`{"type":"denyIf","field":"x","equals":`+tc.operand+`}`))
			_, err := g.Apply(jsontext.Value(tc.body))
			if (tc.denied && !errors.Is(err, effect.ErrDenied)) || (!tc.denied && err != nil) {
				t.Fatalf("denied = %v; error = %v", tc.denied, err)
			}
		})
	}
}

func TestGateBoundsStrictProposalBody(t *testing.T) {
	g := parseGate(t, reviewOnly)
	const limit = 64 << 10
	body := `{"x":"` + strings.Repeat("a", limit-len(`{"x":""}`)) + `"}`
	got, err := g.Apply(jsontext.Value(body))
	if err != nil || string(got) != body {
		t.Fatalf("64 KiB proposal: %d bytes, %v", len(got), err)
	}
	for name, invalid := range map[string]string{
		"oversized input":      body + " ",
		"not an object":        `[]`,
		"duplicate key":        `{"x":1,"x":2}`,
		"duplicate nested key": `{"x":{"same":1,"s\u0061me":2}}`,
		"multiple values":      `{} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			if proposal, err := g.Apply(jsontext.Value(invalid)); proposal != nil || err == nil || errors.Is(err, effect.ErrDenied) {
				t.Fatalf("invalid input produced %d bytes, %v", len(proposal), err)
			}
		})
	}
	expanding := parseGate(t, beforeReview(`{"type":"set","field":"added","value":"value"}`))
	if proposal, err := expanding.Apply(jsontext.Value(body)); proposal != nil || err == nil || errors.Is(err, effect.ErrDenied) {
		t.Fatalf("oversized proposal produced %d bytes, %v", len(proposal), err)
	}
}
