package main

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/testenv"
)

// Gates that are not live harness checks and so have no manifest row.
var nonHarnessGates = map[string]string{
	"TEAMUP_RUN_PLUGIN_RELEASE_CONFORMANCE": "model-free release packaging check run by CI",
}

func manifestRows(t *testing.T) []row {
	t.Helper()
	rows, err := loadManifest(filepath.Join("..", "live-tests.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	os.Exit(m.Run())
}

func liveGatesInTestFile(path string, source any) (map[string]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, source, 0)
	if err != nil {
		return nil, err
	}
	gates := map[string]string{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Body == nil || fn.Type.Params.NumFields() != 1 {
			continue
		}
		pointer, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		selector, ok := pointer.X.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "T" {
			continue
		}
		for node := range ast.Preorder(fn.Body) {
			var key string
			switch node := node.(type) {
			case *ast.BasicLit:
				key = harnessGateLiteral(node)
			case *ast.CallExpr:
				if name, ok := node.Fun.(*ast.SelectorExpr); ok && name.Sel.Name == "Getenv" && len(node.Args) == 1 {
					key = namedHarnessGate(node.Args[0])
				}
			}
			if key != "" {
				gates[fn.Name.Name] = key
				break
			}
		}
	}
	return gates, nil
}

func harnessGateLiteral(literal *ast.BasicLit) string {
	if literal.Kind != token.STRING {
		return ""
	}
	key, err := strconv.Unquote(literal.Value)
	if _, excluded := nonHarnessGates[key]; err == nil && !excluded && liveGatePattern.MatchString(key) {
		return key
	}
	return ""
}

func namedHarnessGate(arg ast.Expr) string {
	id, ok := arg.(*ast.Ident)
	if !ok || id.Obj == nil {
		return ""
	}
	if spec, ok := id.Obj.Decl.(*ast.ValueSpec); ok {
		for index, name := range spec.Names {
			if name.Name == id.Name && index < len(spec.Values) {
				if literal, ok := spec.Values[index].(*ast.BasicLit); ok {
					return harnessGateLiteral(literal)
				}
			}
		}
	}
	return ""
}

func TestLiveGateScanIgnoresNonGateStringsAndComments(t *testing.T) {
	gates, err := liveGatesInTestFile("fixture_test.go", `package fixture
import "testing"

func TestOrdinary(t *testing.T) {
	t.Log("TEAMUP_EXAMPLE_LIVE_MODEL", "IS_LIVE", "TEAMUP_RUN_PLUGIN_RELEASE_CONFORMANCE")
	// t.Log("TEAMUP_RUN_COMMENT_LIVE")
}

func helper(t *testing.T) {
	t.Log("TEAMUP_RUN_HELPER_LIVE")
}
`)
	if err != nil {
		t.Fatal(err)
	}
	if len(gates) != 0 {
		t.Fatalf("found unexpected gates: %v", gates)
	}
}

// Every live-gated test in the repository has exactly one manifest row, and
// every row names a test function that exists in its package.
func TestManifestCoversEveryLiveGatedTest(t *testing.T) {
	root := filepath.Join("..", "..")
	gated := map[string]string{} // "dir:Test" -> gate
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if testenv.IsNestedGitRepository(root, path) {
				return filepath.SkipDir
			}
			switch entry.Name() {
			case ".git", "node_modules", "third_party", "build", ".teamup":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") || strings.Contains(path, filepath.Join("scripts", "livetest")) {
			return nil
		}
		fileGates, err := liveGatesInTestFile(path, nil)
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(root, filepath.Dir(path))
		for name, key := range fileGates {
			gated[filepath.ToSlash(relative)+":"+name] = key
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, r := range manifestRows(t) {
		directory := strings.TrimPrefix(r.Package, "./")
		if r.Module != "." {
			directory = r.Module + "/" + directory
		}
		key := directory + ":" + r.Test
		listed[key] = true
		scannedGate, ok := gated[key]
		if !ok {
			t.Errorf("manifest row %s has no live-gated test function in %s", r.Test, directory)
			continue
		}
		enables := false
		for _, g := range r.Gates {
			enables = enables || (g.Key == scannedGate && g.Value != "")
		}
		if !enables {
			t.Errorf("manifest row %s does not set the test's own gate %s", r.Test, scannedGate)
		}
	}
	for key, gateKey := range gated {
		if !listed[key] {
			t.Errorf("live-gated test %s (%s) has no manifest row", key, gateKey)
		}
	}
	if len(gated) == 0 {
		t.Fatal("scan found no live-gated tests")
	}
}

func testRows() []row {
	return []row{
		{Harness: "copilot", Class: "supported", Tier: "smoke", Status: "runnable", Turns: 2, Module: "m", Package: "./a", Test: "TestSmoke",
			Gates: []gate{{"TEAMUP_RUN_COPILOT_SMOKE_LIVE", "1"}, {"TEAMUP_COPILOT_LIVE_MODEL", "gpt-5-mini"}}},
		{Harness: "copilot", Class: "supported", Tier: "extended", Status: "runnable", Turns: 4, Module: "m", Package: "./a", Test: "TestExtended",
			Gates: []gate{{"TEAMUP_RUN_COPILOT_EXT_LIVE", "1"}}},
		{Harness: "copilot", Class: "supported", Tier: "smoke", Status: "excluded:test-hardcodes-model-auto", Turns: 2, Module: "m", Package: "./a", Test: "TestAuto",
			Gates: []gate{{"TEAMUP_RUN_COPILOT_AUTO_LIVE", "1"}}},
		{Harness: "codex", Class: "supported", Tier: "extended", Status: "runnable", FaultInjection: true, Turns: 1, Module: "m", Package: "./b", Test: "TestCrash",
			Gates: []gate{{"TEAMUP_RUN_CODEX_CRASH_LIVE", "1"}}},
		{Harness: "qwen", Class: "candidate", Tier: "smoke", Status: "runnable", Module: "m", Package: "./c", Test: "TestQwen",
			Gates: []gate{{"TEAMUP_RUN_QWEN_LIVE", "1"}}},
	}
}

func names(rows []row) string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Test)
	}
	return strings.Join(out, ",")
}

func TestSelectionTiersCandidatesAndExclusions(t *testing.T) {
	rows := testRows()
	selected, excluded, err := selectRows(rows, options{Harnesses: []string{"copilot"}, Tier: "smoke"})
	if err != nil || names(selected) != "TestSmoke" || names(excluded) != "TestAuto" {
		t.Fatalf("smoke selected=%s excluded=%s err=%v", names(selected), names(excluded), err)
	}
	selected, _, err = selectRows(rows, options{Harnesses: []string{"copilot"}, Tier: "extended"})
	if err != nil || names(selected) != "TestSmoke,TestExtended" {
		t.Fatalf("extended selected=%s err=%v", names(selected), err)
	}
	selected, _, err = selectRows(rows, options{Candidates: []string{"qwen"}, Tier: "smoke"})
	if err != nil || names(selected) != "TestQwen" {
		t.Fatalf("candidate selected=%s err=%v", names(selected), err)
	}
	for _, opts := range []options{
		{Harnesses: []string{"qwen"}, Tier: "smoke"},
		{Candidates: []string{"copilot"}, Tier: "smoke"},
		{Harnesses: []string{"nope"}, Tier: "smoke"},
	} {
		if _, _, err := selectRows(rows, opts); err == nil {
			t.Errorf("selection %+v was accepted", opts)
		}
	}
}

func TestRowEnvironmentIsolatesGatesAndKeepsOverrides(t *testing.T) {
	r := testRows()[0]
	inherited := []string{"PATH=/bin", "TEAMUP_RUN_CODEX_CRASH_LIVE=1", "TEAMUP_COPILOT_LIVE_MODEL=claude-sonnet", "TEAMUP_RUN_COPILOT_SMOKE_LIVE=0"}
	env, overrides := rowEnvironment(inherited, r)
	joined := strings.Join(env, "\n")
	for _, want := range []string{"PATH=/bin", "TEAMUP_RUN_COPILOT_SMOKE_LIVE=1", "TEAMUP_COPILOT_LIVE_MODEL=claude-sonnet", "GOWORK=off"} {
		if !strings.Contains(joined, want) {
			t.Errorf("environment lacks %s:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "TEAMUP_RUN_CODEX_CRASH_LIVE") {
		t.Errorf("unrelated inherited gate survived:\n%s", joined)
	}
	if len(overrides) != 1 || overrides[0] != "TEAMUP_COPILOT_LIVE_MODEL=claude-sonnet" {
		t.Errorf("overrides = %v", overrides)
	}
	env, overrides = rowEnvironment([]string{"PATH=/bin"}, r)
	if !strings.Contains(strings.Join(env, "\n"), "TEAMUP_COPILOT_LIVE_MODEL=gpt-5-mini") || len(overrides) != 0 {
		t.Errorf("manifest model not applied: env=%v overrides=%v", env, overrides)
	}
	// An optional input (empty manifest value) is forwarded only when set.
	optional := row{Harness: "opencode", Gates: []gate{{"TEAMUP_RUN_OPENCODE_LIVE", "1"}, {"TEAMUP_OPENCODE_LIVE_MODEL", ""}}}
	env, overrides = rowEnvironment([]string{"TEAMUP_OPENCODE_LIVE_MODEL=owner-choice", "TEAMUP_CODEX_MANAGER_MODEL=other"}, optional)
	joined = strings.Join(env, "\n")
	if !strings.Contains(joined, "TEAMUP_OPENCODE_LIVE_MODEL=owner-choice") || len(overrides) != 1 ||
		!strings.Contains(joined, "TEAMUP_CODEX_MANAGER_MODEL=other") {
		t.Errorf("optional override lost or unrelated model input removed: env=%v overrides=%v", env, overrides)
	}
	env, overrides = rowEnvironment(nil, optional)
	if strings.Contains(strings.Join(env, "\n"), "TEAMUP_OPENCODE_LIVE_MODEL") || len(overrides) != 0 {
		t.Errorf("unset optional input was set: env=%v overrides=%v", env, overrides)
	}
}

func TestOutcomeRequiresExactPassEvent(t *testing.T) {
	for name, tc := range map[string]struct {
		events string
		want   string
	}{
		"pass":       {`{"Action":"run","Test":"TestX"}` + "\n" + `{"Action":"pass","Test":"TestX"}`, "pass"},
		"skip":       {`{"Action":"skip","Test":"TestX"}`, "skip"},
		"zero tests": {`{"Action":"pass"}`, "missing"},
		"other test": {`{"Action":"pass","Test":"TestY"}`, "missing"},
		"fail":       {`{"Action":"fail","Test":"TestX"}`, "fail"},
	} {
		if got := outcome([]byte(tc.events), "TestX"); got != tc.want {
			t.Errorf("%s: outcome = %q, want %q", name, got, tc.want)
		}
	}
}

func TestRunRefusalsDryRunAndResults(t *testing.T) {
	rows := testRows()
	calls := 0
	fake := func(events string) execFunc {
		return func(string, []string, []string) ([]byte, error) { calls++; return []byte(events), nil }
	}
	invoke := func(opts options, execute execFunc) (int, string) {
		var out bytes.Buffer
		code := run(&out, t.TempDir(), t.TempDir(), rows, opts, []string{"PATH=/bin"}, execute)
		return code, out.String()
	}
	if code, out := invoke(options{Harnesses: []string{"codex"}, Tier: "extended", MaxTurns: 8, Timeout: time.Minute}, fake("")); code != 2 || !strings.Contains(out, "--yes") || calls != 0 {
		t.Fatalf("fault injection without --yes: code=%d calls=%d out=%s", code, calls, out)
	}
	if code, out := invoke(options{Harnesses: []string{"copilot"}, Tier: "extended", MaxTurns: 5, Timeout: time.Minute}, fake("")); code != 2 || !strings.Contains(out, "exceed --max-turns") || calls != 0 {
		t.Fatalf("turn budget: code=%d calls=%d out=%s", code, calls, out)
	}
	if code, out := invoke(options{Harnesses: []string{"copilot"}, Tier: "smoke", MaxTurns: 8, DryRun: true, Timeout: time.Minute}, fake("")); code != 0 || calls != 0 ||
		!strings.Contains(out, "Dry run") || !strings.Contains(out, "TestAuto (test-hardcodes-model-auto)") || !strings.Contains(out, "not an enforced spend cap") {
		t.Fatalf("dry run: code=%d calls=%d out=%s", code, calls, out)
	}
	if code, out := invoke(options{Harnesses: []string{"copilot"}, Tier: "smoke", MaxTurns: 8, Timeout: time.Minute},
		fake(`{"Action":"pass","Test":"TestSmoke"}`)); code != 0 || calls != 1 || !strings.Contains(out, "All 1 rows passed") {
		t.Fatalf("pass run: code=%d calls=%d out=%s", code, calls, out)
	}
	if code, out := invoke(options{Harnesses: []string{"copilot"}, Tier: "smoke", MaxTurns: 8, Timeout: time.Minute},
		fake(`{"Action":"skip","Test":"TestSmoke"}`)); code != 1 || !strings.Contains(out, "SKIP") {
		t.Fatalf("skip must fail: code=%d out=%s", code, out)
	}
	exitFailure := func(string, []string, []string) ([]byte, error) {
		return []byte(`{"Action":"pass","Test":"TestSmoke"}`), errors.New("exit status 1")
	}
	if code, out := invoke(options{Harnesses: []string{"copilot"}, Tier: "smoke", MaxTurns: 8, Timeout: time.Minute}, exitFailure); code != 1 ||
		!strings.Contains(out, "FAIL") || !strings.Contains(out, "process exited") {
		t.Fatalf("pass event with failed process must fail: code=%d out=%s", code, out)
	}
	readOnly := filepath.Join(t.TempDir(), "logs")
	if err := os.Mkdir(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	run(&out, t.TempDir(), readOnly, rows, options{Harnesses: []string{"copilot"}, Tier: "smoke", MaxTurns: 8, Timeout: time.Minute},
		[]string{"PATH=/bin"}, fake(`{"Action":"pass","Test":"TestSmoke"}`))
	if !strings.Contains(out.String(), "log not saved") {
		t.Fatalf("log write failure hidden: %s", out.String())
	}
}

func TestExactTestSelectionNarrowsAndRefusesUnknownNames(t *testing.T) {
	rows := []row{
		{Harness: "claude", Class: "supported", Tier: "smoke", Status: "runnable", Test: "TestLiveA"},
		{Harness: "claude", Class: "supported", Tier: "smoke", Status: "runnable", Test: "TestLiveB"},
		{Harness: "claude", Class: "supported", Tier: "extended", Status: "runnable", Test: "TestLiveC"},
	}
	selected, excluded, err := selectRows(rows, options{Harnesses: []string{"claude"}, Tier: "smoke", Tests: []string{"TestLiveB"}})
	if err != nil || len(selected) != 1 || selected[0].Test != "TestLiveB" || len(excluded) != 0 {
		t.Fatalf("exact selection = %+v %+v %v", selected, excluded, err)
	}
	for _, name := range []string{"TestLiveMissing", "TestLiveC"} {
		if _, _, err := selectRows(rows, options{Harnesses: []string{"claude"}, Tier: "smoke", Tests: []string{name}}); err == nil {
			t.Fatalf("%s outside the selection was accepted", name)
		}
	}
	opts, err := parseOptions([]string{"claude", "--test", "TestLiveA", "--test", "TestLiveB", "--dry-run"})
	if err != nil || len(opts.Tests) != 2 {
		t.Fatalf("parse --test = %+v %v", opts, err)
	}
}

func TestTrustedDirIsAnExactOptionalInput(t *testing.T) {
	r := row{Harness: "claude", Gates: []gate{{Key: "TEAMUP_RUN_CLAUDE_SESSION_MESSAGE_LIVE", Value: "1"}, {Key: "TEAMUP_CLAUDE_TRUSTED_DIR", Value: ""}}}
	env, overrides := rowEnvironment([]string{"TEAMUP_CLAUDE_TRUSTED_DIR=/home/owner/teamup-live-trusted", "TEAMUP_OTHER_SETTING=x"}, r)
	if !contains(env, "TEAMUP_CLAUDE_TRUSTED_DIR=/home/owner/teamup-live-trusted") || len(overrides) != 1 || overrides[0] != "TEAMUP_CLAUDE_TRUSTED_DIR=/home/owner/teamup-live-trusted" {
		t.Fatalf("a supplied trusted dir was not preserved: env=%v overrides=%v", env, overrides)
	}
	env, overrides = rowEnvironment(nil, r)
	for _, entry := range env {
		if strings.HasPrefix(entry, "TEAMUP_CLAUDE_TRUSTED_DIR=") {
			t.Fatalf("an unset optional input was exported as %q", entry)
		}
	}
	if len(overrides) != 0 {
		t.Fatalf("overrides without input = %v", overrides)
	}
	if isOverridable("TEAMUP_OTHER_SETTING") || isOverridable("TEAMUP_CLAUDE_TRUSTED") {
		t.Fatal("an arbitrary key became overridable")
	}

	r.Class, r.Tier, r.Status, r.Test, r.Turns, r.Model, r.Module, r.Package =
		"supported", "extended", "runnable", "TestLiveBackground", 2, "haiku", ".", "./cmd/teamup-core"
	dryRun := func(inherited []string) string {
		var out bytes.Buffer
		opts := options{Harnesses: []string{"claude"}, Tier: "extended", MaxTurns: 8, DryRun: true, Timeout: time.Minute}
		if code := run(&out, t.TempDir(), t.TempDir(), []row{r}, opts, inherited, nil); code != 0 {
			t.Fatalf("dry run code=%d out=%s", code, out.String())
		}
		return out.String()
	}
	out := dryRun([]string{"PATH=/bin", "TEAMUP_CLAUDE_TRUSTED_DIR=/home/owner/teamup-live-trusted"})
	if !strings.Contains(out, "model=haiku inputs=TEAMUP_CLAUDE_TRUSTED_DIR=/home/owner/teamup-live-trusted") ||
		!strings.Contains(out, "TEAMUP_RUN_CLAUDE_SESSION_MESSAGE_LIVE=1 TEAMUP_CLAUDE_TRUSTED_DIR=/home/owner/teamup-live-trusted") {
		t.Fatalf("dry run with a trusted dir:\n%s", out)
	}
	if out := dryRun([]string{"PATH=/bin"}); strings.Contains(out, "TEAMUP_CLAUDE_TRUSTED_DIR") || !strings.Contains(out, "model=haiku\n") {
		t.Fatalf("dry run without a trusted dir:\n%s", out)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
