package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const oldVersions = "unknown\tcustom\t2026-01-01T00:00:00Z\nclaude\t1\t2026-01-01T00:00:00Z\ncodex\t2\t2026-01-01T00:00:00Z\n"

type changedFixture struct {
	t        *testing.T
	root     string
	opts     options
	rows     []row
	versions map[string]string
	errors   map[string]error
	failed   string
	probes   []string
	calls    []string
}

func newChangedFixture(t *testing.T, initial string) *changedFixture {
	t.Helper()
	root := t.TempDir()
	scripts := filepath.Join(root, "scripts")
	if err := os.Mkdir(scripts, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &changedFixture{
		t: t, root: root, opts: options{State: filepath.Join(root, "versions.tsv"), MaxTurns: 8, Timeout: time.Minute},
		rows: []row{
			{Harness: "claude", Class: "supported", Tier: "smoke", Status: "runnable", Turns: 2, Test: "TestClaude"},
			{Harness: "codex", Class: "supported", Tier: "smoke", Status: "runnable", Turns: 3, Test: "TestCodex"},
			{Harness: "amp", Class: "candidate", Tier: "smoke", Status: "runnable", Test: "TestAmp"},
			{Harness: "codex", Class: "supported", Tier: "smoke", Status: "runnable", FaultInjection: true, Test: "TestFault"},
			{Harness: "codex", Class: "supported", Tier: "extended", Status: "runnable", Test: "TestExtended"},
		},
		versions: map[string]string{"claude": "  1  \nother output\n", "codex": "2\n"},
		errors:   map[string]error{},
	}
	f.apps("claude\tclaude --version\ncodex\tcodex --version\namp\tamp --version\n")
	if initial != "" {
		if err := os.WriteFile(f.opts.State, []byte(initial), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *changedFixture) apps(body string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.root, "scripts", "live-harnesses.tsv"), []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *changedFixture) run(wantCode int, wantCalls []string, lines ...string) string {
	f.t.Helper()
	f.calls, f.probes = nil, nil
	var out bytes.Buffer
	wantLine := 0
	code := runChanged(&out, f.root, filepath.Join(f.root, "logs"), f.rows, f.opts, nil,
		func(_ string, _ []string, args []string) ([]byte, error) {
			name := strings.Trim(args[3], "^$")
			f.calls = append(f.calls, name)
			action := "pass"
			if name == f.failed {
				action = "fail"
			}
			return []byte(fmt.Sprintf("{\"Action\":%q,\"Test\":%q}\n", action, name)), nil
		},
		func(ctx context.Context, args []string) ([]byte, error) {
			deadline, ok := ctx.Deadline()
			if remaining := time.Until(deadline); !ok || remaining > 30*time.Second || remaining < 29*time.Second {
				f.t.Fatalf("version deadline: %s, present=%t", remaining, ok)
			}
			if len(args) != 2 || args[1] != "--version" {
				f.t.Fatalf("version command: %v", args)
			}
			name := args[0]
			f.probes = append(f.probes, name)
			return []byte(f.versions[name]), f.errors[name]
		})
	if code != wantCode || !slices.Equal(f.calls, wantCalls) {
		f.t.Fatalf("code=%d, row calls=%v, want %d and %v\n%s", code, f.calls, wantCode, wantCalls, &out)
	}
	for _, line := range lines {
		offset := strings.Index(out.String()[wantLine:], line)
		if offset < 0 {
			f.t.Fatalf("output missing %q in order:\n%s", line, &out)
		}
		wantLine += offset + len(line)
	}
	return out.String()
}

func (f *changedFixture) state() string {
	f.t.Helper()
	body, err := os.ReadFile(f.opts.State)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(body)
}

func TestChangedRecordsFirstRun(t *testing.T) {
	f := newChangedFixture(t, "")
	f.run(0, []string{"TestClaude", "TestCodex"}, "  claude  none -> 1: running 1 smoke rows\n", "  codex  none -> 2: running 1 smoke rows\n", "Results:")
	if !slices.Equal(f.probes, []string{"claude", "codex"}) {
		t.Fatalf("version commands = %v", f.probes)
	}
	for _, name := range []string{"claude-TestClaude", "codex-TestCodex"} {
		if body, err := os.ReadFile(filepath.Join(f.root, "logs", name+".jsonl")); err != nil || !bytes.Contains(body, []byte(`"Action":"pass"`)) {
			t.Fatalf("row log %s: %s, %v", name, body, err)
		}
	}
	info, err := os.Stat(f.opts.State)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode = %o", info.Mode().Perm())
	}
	for i, line := range strings.Split(strings.TrimSuffix(f.state(), "\n"), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 3 || i > 1 || fields[0] != []string{"claude", "codex"}[i] || fields[1] != []string{"1", "2"}[i] {
			t.Fatalf("unexpected state row %q", line)
		}
		if _, err := time.Parse(time.RFC3339, fields[2]); err != nil || !strings.HasSuffix(fields[2], "Z") {
			t.Fatalf("invalid UTC timestamp %q", fields[2])
		}
	}
	if got := strings.Count(f.state(), "\n"); got != 2 {
		t.Fatalf("state has %d rows", got)
	}
}

func TestChangedSkipsUnchangedVersions(t *testing.T) {
	f := newChangedFixture(t, oldVersions)
	f.run(0, nil, "  claude  1 unchanged\n", "  codex  2 unchanged\n")
	if got := f.state(); got != oldVersions {
		t.Fatalf("state changed: %q", got)
	}
}

func TestChangedKeepsFailedVersionAndRetries(t *testing.T) {
	f := newChangedFixture(t, oldVersions)
	f.versions["claude"], f.failed = "3", "TestClaude"
	f.run(1, []string{"TestClaude"}, "claude  1 -> 3: running 1 smoke rows", "codex  2 unchanged", "FAIL")
	if got := f.state(); got != oldVersions {
		t.Fatalf("state after failure: %q", got)
	}
	f.failed = ""
	f.run(0, []string{"TestClaude"}, "claude  1 -> 3: running 1 smoke rows", "PASS")
	want := strings.Split(oldVersions, "\n")
	got := strings.Split(f.state(), "\n")
	if len(got) != len(want) || got[0] != want[0] || got[2] != want[2] || !strings.HasPrefix(got[1], "claude\t3\t") {
		t.Fatalf("state after retry: %q", got)
	}
}

func TestChangedRecordsOtherPassingAppsDespiteFailure(t *testing.T) {
	f := newChangedFixture(t, oldVersions)
	f.versions["claude"], f.versions["codex"], f.failed = "3", "4", "TestClaude"
	f.run(1, []string{"TestClaude", "TestCodex"}, "FAIL", "PASS")
	if state := f.state(); !strings.Contains(state, "claude\t1\t2026-01-01T00:00:00Z\n") || !strings.Contains(state, "codex\t4\t") {
		t.Fatalf("state after mixed results: %q", state)
	}
}

func TestChangedVersionFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
		line string
	}{
		{"missing", exec.ErrNotFound, 0, "not installed"},
		{"nonzero", errors.New("exit status 1"), 1, "version unreadable: exit status 1"},
		{"timeout", context.DeadlineExceeded, 1, "version unreadable:"},
		{"empty", nil, 1, "version unreadable:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newChangedFixture(t, oldVersions)
			f.versions["claude"], f.errors["claude"] = "\nsecond line", tc.err
			f.run(tc.code, nil, "  claude  "+tc.line, "  codex  2 unchanged")
			if got := f.state(); got != oldVersions {
				t.Fatalf("state changed: %q", got)
			}
		})
	}
}

func TestChangedRecordsAppWithoutShortCheck(t *testing.T) {
	f := newChangedFixture(t, oldVersions)
	f.apps("claude\tclaude --version\ncodex\tcodex --version\nantigravity\tagy --version\namp\tamp --version\n")
	f.versions["agy"] = "5"
	f.rows = append(f.rows, row{Harness: "antigravity", Class: "supported", Tier: "smoke", Status: "excluded:requires setup", Test: "TestAntigravity"})
	f.run(0, nil, "antigravity  none -> 5: no short check", "TestAntigravity (requires setup)")
	if state := f.state(); !strings.HasPrefix(state, oldVersions) || !strings.Contains(state, "antigravity\t5\t") {
		t.Fatalf("state = %q", state)
	}
	// Antigravity can also be listed before its first test row.
	f.rows = f.rows[:len(f.rows)-1]
	f.run(0, nil, "antigravity  5 unchanged")
}

func TestChangedRefusesOverBudget(t *testing.T) {
	f := newChangedFixture(t, "")
	f.opts.MaxTurns = 4
	f.run(2, nil, "Selected 2 rows; declared turn estimate 5", "declared turns 5 exceed --max-turns 4; refusing")
	if _, err := os.Stat(f.opts.State); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state exists or is inaccessible: %v", err)
	}
}

func TestChangedRefusesOverflowingTurnTotal(t *testing.T) {
	f := newChangedFixture(t, "")
	f.rows[0].Turns = math.MaxInt
	total := fmt.Sprint(uint64(math.MaxInt) + 3)
	f.run(2, nil, "Selected 2 rows; declared turn estimate "+total, "TestClaude", "TestCodex", "declared turns "+total+" exceed --max-turns 8; refusing")
	if _, err := os.Stat(f.opts.State); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state exists or is inaccessible: %v", err)
	}
}

func TestChangedDryRunLeavesStateAlone(t *testing.T) {
	f := newChangedFixture(t, oldVersions)
	f.opts.DryRun, f.versions["codex"] = true, "3"
	f.run(0, nil, "Selected 1 rows", "TestCodex", "Dry run: nothing executed.")
	if got := f.state(); got != oldVersions {
		t.Fatalf("state changed: %q", got)
	}
}

func TestChangedRejectsIncompatibleOptions(t *testing.T) {
	state := filepath.Join(t.TempDir(), "versions.tsv")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"claude"}, "claude"},
		{[]string{"--candidate", "amp"}, "--candidate"},
		{[]string{"--test", "TestClaude"}, "--test"},
		{[]string{"--tier", "smoke"}, "--tier"},
		{[]string{"--yes=false"}, "--yes"},
	} {
		_, err := parseOptions(append([]string{"--changed", "--state", state}, tc.args...))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("arguments %v: %v, want error naming %q", tc.args, err, tc.want)
		}
	}
	if _, err := parseOptions([]string{"--changed"}); err == nil || !strings.Contains(err.Error(), "--state") {
		t.Errorf("missing state: %v", err)
	}
	if _, err := parseOptions([]string{"--changed", "--state", state, "--timeout", "2m", "--max-turns", "5"}); err != nil {
		t.Errorf("valid changed options: %v", err)
	}
	if _, err := parseOptions([]string{"--changed", "--state", filepath.Join(state, "nested.tsv")}); err == nil || !strings.Contains(err.Error(), "--state") {
		t.Errorf("missing state parent: %v", err)
	}
}

func TestChangedRejectsManifestMismatchBeforeProbes(t *testing.T) {
	f := newChangedFixture(t, "")
	f.apps("claude\tclaude --version\ncodex\tcodex --version\n")
	f.run(2, nil, "amp")
	if len(f.probes) != 0 {
		t.Fatalf("version probes ran: %v", f.probes)
	}
	f.apps("claude\tclaude --version\ncodex\tcodex --version\namp\tamp --version\nextra\textra --version\n")
	f.run(2, nil, "extra")
	if len(f.probes) != 0 {
		t.Fatalf("version probes ran: %v", f.probes)
	}
}

func TestChangedVersionCommandStopsAtDeadline(t *testing.T) {
	// Using exec keeps the only process owned by CommandContext.
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = readVersion([]string{sleep, "60"}, runVersionCommand)
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) || elapsed < 30*time.Second || elapsed >= 35*time.Second {
		t.Fatalf("version returned after %s with %v, want a deadline at 30 seconds", elapsed, err)
	}
}

func TestChangedShippingManifestsAgree(t *testing.T) {
	checks, err := loadHarnessVersionChecks(filepath.Join("..", "live-harnesses.tsv"), manifestRows(t))
	if err != nil {
		t.Fatal(err)
	}
	wantNames := []string{"claude", "codex", "opencode", "copilot", "antigravity"}
	wantCommands := []string{"claude", "codex", "opencode", "copilot", "agy"}
	if len(checks) != len(wantNames) {
		t.Fatalf("supported version checks = %v", checks)
	}
	for i, check := range checks {
		if check.name != wantNames[i] || !slices.Equal(check.command, []string{wantCommands[i], "--version"}) {
			t.Errorf("unexpected version check %v", check)
		}
	}
}
