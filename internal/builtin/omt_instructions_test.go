package builtin

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"strings"
	"testing"
)

func instructionsTestHost(t *testing.T) Host {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return Host{Root: root}
}

func instructionsTestCatalog(t *testing.T, host Host, file string, packages map[string]instructionsPackage) {
	t.Helper()
	data, err := json.Marshal(instructionsCatalog{Version: 1, Packages: packages})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Root.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func instructionsTestPage(t *testing.T, host Host, plugin Plugin, op, key, input string) Page {
	t.Helper()
	p, err := plugin.Open(context.Background(), host, Request{Op: op, Key: key, Input: input})
	if err != nil {
		t.Fatalf("%s %s: %v", op, key, err)
	}
	return p
}

func instructionsTestAction(t *testing.T, page Page, op string) Action {
	t.Helper()
	for _, a := range page.Actions {
		if a.Op == op {
			return a
		}
	}
	t.Fatalf("missing %s action on %q", op, page.Text)
	return Action{}
}

func instructionsTestNoAction(t *testing.T, page Page, op string) {
	t.Helper()
	for _, a := range page.Actions {
		if a.Op == op {
			t.Fatalf("unexpected %s action on %q", op, page.Text)
		}
	}
}

func instructionsTestDo(t *testing.T, host Host, plugin Plugin, page Page, op string) Page {
	t.Helper()
	a := instructionsTestAction(t, page, op)
	return instructionsTestPage(t, host, plugin, a.Op, a.Key, "")
}

func instructionsTestActivate(t *testing.T, host Host, plugin Plugin, id string) {
	t.Helper()
	v := instructionsTestPage(t, host, plugin, "version", id+":v1", "")
	instructionsTestDo(t, host, plugin, v, "install")
	v = instructionsTestPage(t, host, plugin, "version", id+":v1", "")
	instructionsTestDo(t, host, plugin, v, "activate")
}

func TestOMTSkillPinUpdateRollbackAndRevoke(t *testing.T) {
	host := instructionsTestHost(t)
	v1 := instructionsVersion{Version: "v1", Kind: "skill", Scope: "demo", Match: "src/*.go", Text: "First approved wording."}
	v2 := instructionsVersion{Version: "v2", Kind: "skill", Scope: "demo", Match: "src/*.go", Text: "Updated approved wording."}
	packages := map[string]instructionsPackage{
		"go-style": {Source: "team-handbook", Versions: []instructionsVersion{v1}},
		"general":  {Source: "other", Versions: []instructionsVersion{{Version: "v1", Kind: "skill", Scope: "global", Text: "Not selected."}}},
	}
	instructionsTestCatalog(t, host, skillsModule.catalogFile, packages)
	search := instructionsTestPage(t, host, skillsPlugin, "search", "", "HANDBOOK")
	for _, a := range search.Actions {
		if a.Op == "inspect" && a.Key != "go-style" {
			t.Fatalf("unrelated result: %+v", a)
		}
	}
	pkg := instructionsTestDo(t, host, skillsPlugin, search, "inspect")
	view := instructionsTestDo(t, host, skillsPlugin, pkg, "version")
	if view.Context != "" || !strings.Contains(view.Text, v1.Text) || !strings.Contains(view.Text, "team-handbook") {
		t.Fatalf("unreviewable package: %+v", view)
	}
	install := instructionsTestAction(t, view, "install")
	if install.Confirm == "" {
		t.Fatal("installation does not ask for confirmation")
	}
	instructionsTestDo(t, host, skillsPlugin, view, "install")
	if _, err := skillsPlugin.Open(context.Background(), host, Request{Op: install.Op, Key: install.Key}); !errors.Is(err, instructionsStale) {
		t.Fatalf("replayed installation accepted: %v", err)
	}
	request := Request{Op: "preview", Input: "go-style demo src/main.go"}
	if p, err := skillsPlugin.Open(context.Background(), host, request); err == nil || p.Context != "" {
		t.Fatalf("inactive skill provided context: %+v, %v", p, err)
	}
	view = instructionsTestPage(t, host, skillsPlugin, "version", "go-style:v1", "")
	instructionsTestDo(t, host, skillsPlugin, view, "activate")
	for _, input := range []string{"go-style other src/main.go", "go-style demo src/main.txt", "go-style demo src/sub/main.go", "go-style demo ../main.go"} {
		if p, err := skillsPlugin.Open(context.Background(), host, Request{Op: "preview", Input: input}); err == nil || p.Context != "" {
			t.Fatalf("out-of-scope preview %q accepted: %+v, %v", input, p, err)
		}
	}
	preview := instructionsTestPage(t, host, skillsPlugin, request.Op, "", request.Input)
	prepared := instructionsTestDo(t, host, skillsPlugin, preview, "prepare")
	if preview.Context != "" || !strings.Contains(preview.Text, v1.Text) || !strings.Contains(prepared.Context, "go-style@v1") || !strings.HasSuffix(prepared.Context, v1.Text) {
		t.Fatalf("incorrect review or application: %+v; %+v", preview, prepared)
	}
	packages["go-style"] = instructionsPackage{Source: "team-handbook", Versions: []instructionsVersion{v2, v1}}
	instructionsTestCatalog(t, host, skillsModule.catalogFile, packages)
	stillPinned := instructionsTestPage(t, host, skillsPlugin, request.Op, "", request.Input)
	if !strings.Contains(stillPinned.Text, v1.Text) || strings.Contains(stillPinned.Text, v2.Text) {
		t.Fatalf("unreviewed update replaced pin: %+v", stillPinned)
	}
	oldPrepare := instructionsTestAction(t, preview, "prepare")
	if p, err := skillsPlugin.Open(context.Background(), host, Request{Op: oldPrepare.Op, Key: oldPrepare.Key}); !errors.Is(err, instructionsStale) || p.Context != "" {
		t.Fatalf("stale preview accepted after source edit: %+v, %v", p, err)
	}
	view = instructionsTestPage(t, host, skillsPlugin, "version", "go-style:v2", "")
	pkg = instructionsTestDo(t, host, skillsPlugin, view, "install")
	if p, err := skillsPlugin.Open(context.Background(), host, request); err == nil || p.Context != "" {
		t.Fatalf("replacement inherited activation: %+v, %v", p, err)
	}
	pkg = instructionsTestDo(t, host, skillsPlugin, pkg, "rollback")
	if !strings.Contains(pkg.Text, "Pinned: v1 (inactive)") {
		t.Fatalf("rollback did not restore inactive original: %+v", pkg)
	}
	view = instructionsTestPage(t, host, skillsPlugin, "version", "go-style:v1", "")
	instructionsTestDo(t, host, skillsPlugin, view, "activate")
	preview = instructionsTestPage(t, host, skillsPlugin, request.Op, "", request.Input)

	v1.Text = "Unreviewed reuse of the v1 version label."
	packages["go-style"] = instructionsPackage{Source: "team-handbook", Versions: []instructionsVersion{v2, v1}}
	instructionsTestCatalog(t, host, skillsModule.catalogFile, packages)
	if p, err := skillsPlugin.Open(context.Background(), host, request); err == nil || p.Context != "" {
		t.Fatalf("edited source inherited activation: %+v, %v", p, err)
	}
	oldPrepare = instructionsTestAction(t, preview, "prepare")
	if p, err := skillsPlugin.Open(context.Background(), host, Request{Op: oldPrepare.Op, Key: oldPrepare.Key}); !errors.Is(err, instructionsStale) || p.Context != "" {
		t.Fatalf("stale preview accepted after revocation: %+v, %v", p, err)
	}
	delete(packages, "go-style")
	instructionsTestCatalog(t, host, skillsModule.catalogFile, packages)
	pkg = instructionsTestPage(t, host, skillsPlugin, "inspect", "go-style", "")
	instructionsTestNoAction(t, pkg, "rollback")
	instructionsTestDo(t, host, skillsPlugin, pkg, "remove")
	if _, err := skillsPlugin.Open(context.Background(), host, Request{Op: "inspect", Key: "go-style"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("removed and unlisted package is still available: %v", err)
	}
}

func TestOMTRulesPrecedenceAndLiteralHooks(t *testing.T) {
	host := instructionsTestHost(t)
	rule := func(scope, slot, match, text string, priority int) instructionsPackage {
		return instructionsPackage{Source: "team", Versions: []instructionsVersion{{Version: "v1", Kind: "rule", Scope: scope, Slot: slot, Match: match, Text: text, Priority: priority}}}
	}
	hook := func(scope, behavior, text string) instructionsPackage {
		return instructionsPackage{Source: "team", Versions: []instructionsVersion{{Version: "v1", Kind: "hook", Scope: scope, Hook: behavior, Text: text}}}
	}
	packages := map[string]instructionsPackage{
		"global-rule":  rule("global", "style", "", "Global wording.", 100),
		"project-rule": rule("demo", "style", "src/*.go", "Project wording.", -100),
		"conflicting":  rule("demo", "style", "src/*.go", "Conflicting wording.", -100),
		"start":        hook("demo", "prepend", "Literal $HOME and $(pwd)."),
		"end":          hook("demo", "append", "Review the proposed changes."),
	}
	instructionsTestCatalog(t, host, rulesModule.catalogFile, packages)
	for _, id := range []string{"global-rule", "project-rule", "start", "end"} {
		instructionsTestActivate(t, host, rulesPlugin, id)
	}
	preview := instructionsTestPage(t, host, rulesPlugin, "preview", "", "demo src/main.go")
	if preview.Context != "" || !strings.Contains(preview.Text, "Overridden in style: global-rule@v1") {
		t.Fatalf("missing review evidence: %+v", preview)
	}
	review := instructionsTestAction(t, preview, "prepare")
	forged := strings.Replace(review.Key, ":demo:", ":other:", 1)
	if p, err := rulesPlugin.Open(context.Background(), host, Request{Op: review.Op, Key: forged}); !errors.Is(err, ErrInvalid) || p.Context != "" {
		t.Fatalf("changed preview destination accepted: %+v, %v", p, err)
	}
	prepared := instructionsTestDo(t, host, rulesPlugin, preview, "prepare")
	want := "[hook start@v1 (team, demo)]\nLiteral $HOME and $(pwd).\n\n[rule project-rule@v1 (team, demo)]\nProject wording.\n\n[hook end@v1 (team, demo)]\nReview the proposed changes."
	if prepared.Context != want {
		t.Fatalf("context = %q; want %q", prepared.Context, want)
	}
	other := instructionsTestPage(t, host, rulesPlugin, "preview", "", "other src/main.go")
	global := instructionsTestDo(t, host, rulesPlugin, other, "prepare")
	if !strings.HasSuffix(global.Context, "Global wording.") || strings.Contains(global.Context, "hook") {
		t.Fatalf("scope mismatch: %q", global.Context)
	}
	instructionsTestActivate(t, host, rulesPlugin, "conflicting")
	conflict := instructionsTestPage(t, host, rulesPlugin, "preview", "", "demo src/main.go")
	instructionsTestNoAction(t, conflict, "prepare")
	if conflict.Context != "" || !strings.Contains(conflict.Text, "Conflict in style: conflicting@v1") || strings.Contains(conflict.Text, "Conflicting wording.") {
		t.Fatalf("incorrect conflict preview: %+v", conflict)
	}
	stale := instructionsTestAction(t, preview, "prepare")
	if p, err := rulesPlugin.Open(context.Background(), host, Request{Op: stale.Op, Key: stale.Key}); !errors.Is(err, instructionsStale) || p.Context != "" {
		t.Fatalf("conflicting state accepted stale prepare: %+v, %v", p, err)
	}
	pkg := instructionsTestPage(t, host, rulesPlugin, "inspect", "conflicting", "")
	deactivate := instructionsTestAction(t, pkg, "deactivate")
	if _, err := rulesPlugin.Open(context.Background(), host, Request{Op: "remove", Key: deactivate.Key}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("review of a different mutation accepted: %v", err)
	}
	instructionsTestDo(t, host, rulesPlugin, pkg, "deactivate")
	delete(packages, "project-rule")
	instructionsTestCatalog(t, host, rulesModule.catalogFile, packages)
	preview = instructionsTestPage(t, host, rulesPlugin, "preview", "", "demo src/main.go")
	prepared = instructionsTestDo(t, host, rulesPlugin, preview, "prepare")
	if !strings.Contains(preview.Text, "Omitted changed or revoked pins: project-rule") || strings.Contains(prepared.Context, "Project wording.") || !strings.Contains(prepared.Context, "Global wording.") {
		t.Fatalf("revoked rule affected context: %+v; %+v", preview, prepared)
	}
}

func TestOMTInstructionsRejectsUnauthorizedCatalogs(t *testing.T) {
	const skill = `{"version":1,"packages":{"test":{"source":"team","versions":[{"version":"v1","kind":"skill","scope":"global","text":"denied body"}]}}}`
	const executable = `{"version":1,"packages":{"test":{"source":"team","versions":[{"version":"v1","kind":"hook","scope":"global","hook":"append","text":"denied body","exec":"pwd"}]}}}`
	const approval = `{"version":1,"packages":{"test":{"source":"team","versions":[{"version":"v1","kind":"hook","scope":"global","hook":"grant","text":"denied body"}]}}}`
	for _, tc := range []struct {
		name, filename, body string
		plugin               Plugin
		mode                 os.FileMode
	}{
		{"skills in rules catalog", rulesModule.catalogFile, skill, rulesPlugin, 0600},
		{"executable hook", rulesModule.catalogFile, executable, rulesPlugin, 0600},
		{"self-granting hook", rulesModule.catalogFile, approval, rulesPlugin, 0600},
		{"nonprivate catalog", skillsModule.catalogFile, skill, skillsPlugin, 0644},
		{"catalog symlink", skillsModule.catalogFile, skill, skillsPlugin, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := instructionsTestHost(t)
			name, mode := tc.filename, tc.mode
			if mode == 0 {
				name, mode = "other.json", 0600
				if err := host.Root.Symlink(name, tc.filename); err != nil {
					t.Fatal(err)
				}
			}
			if err := host.Root.WriteFile(name, []byte(tc.body), mode); err != nil {
				t.Fatal(err)
			}
			p := instructionsTestPage(t, host, tc.plugin, "open", "", "")
			if !strings.Contains(p.Text, "Unavailable:") || strings.Contains(p.Text, "denied body") || len(p.Actions) != 0 || p.Context != "" {
				t.Fatalf("invalid catalog was discoverable: %+v", p)
			}
			if p, err := tc.plugin.Open(context.Background(), host, Request{Op: "version", Key: "test:v1"}); err == nil || p.Text != "" || p.Context != "" {
				t.Fatalf("invalid catalog inspect succeeded: %+v, %v", p, err)
			}
		})
	}
}

func TestOMTRulesDoesNotPreparePartialContext(t *testing.T) {
	host := instructionsTestHost(t)
	packages := make(map[string]instructionsPackage)
	for _, id := range []string{"one", "two", "three"} {
		packages[id] = instructionsPackage{Source: "test", Versions: []instructionsVersion{{
			Version: "v1", Kind: "rule", Scope: "global", Slot: id, Text: strings.Repeat("x", instructionsMaxText),
		}}}
	}
	instructionsTestCatalog(t, host, rulesModule.catalogFile, packages)
	for id := range packages {
		instructionsTestActivate(t, host, rulesPlugin, id)
	}
	preview := instructionsTestPage(t, host, rulesPlugin, "preview", "", "global")
	instructionsTestNoAction(t, preview, "prepare")
	if preview.Context != "" || !strings.Contains(preview.Text, "exceeds 12 KiB") || strings.Contains(preview.Text, "xxxx") {
		t.Fatalf("oversized preview returned partial content: %q", preview.Text)
	}
}
