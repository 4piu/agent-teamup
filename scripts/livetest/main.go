// Command livetest runs selected live harness tests from scripts/live-tests.tsv.
// It never runs a test the caller did not select, refuses fault-injection rows
// without --yes, and reports a row as passed only when go test emits a pass
// event for exactly that test.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type row struct {
	Harness, Class, Tier, Status string
	FaultInjection               bool
	Turns                        int
	Model, Module, Package, Test string
	Gates                        []gate
}

type gate struct{ Key, Value string }

type options struct {
	Changed    bool
	State      string
	Harnesses  []string
	Candidates []string
	Tier       string
	Yes        bool
	DryRun     bool
	MaxTurns   int
	Timeout    time.Duration
	// Tests, when set, narrows the selection to exactly these test names.
	Tests []string
}

// execFunc runs one go test invocation and returns its JSON event stream.
type execFunc func(dir string, env []string, args []string) ([]byte, error)

// Only real gates are isolated; model/effort inputs are never gates.
var liveGatePattern = regexp.MustCompile(`^TEAMUP_(RUN_[A-Z0-9_]+|[A-Z0-9_]+_LIVE)$`)

func main() {
	root, err := repositoryRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, "live-test:", err)
		os.Exit(2)
	}
	opts, err := parseOptions(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "live-test:", err)
		os.Exit(2)
	}
	rows, err := loadManifest(filepath.Join(root, "scripts", "live-tests.tsv"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "live-test:", err)
		os.Exit(2)
	}
	logDir := filepath.Join(root, "build", "live", time.Now().UTC().Format("20060102T150405Z"))
	if opts.Changed {
		os.Exit(runChanged(os.Stdout, root, logDir, rows, opts, os.Environ(), goTest, runVersionCommand))
	}
	code := run(os.Stdout, root, logDir, rows, opts, os.Environ(), goTest)
	os.Exit(code)
}

func repositoryRoot() (string, error) {
	output, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("locate repository root: %w", err)
	}
	return strings.TrimSpace(string(output)), nil
}

func parseOptions(args []string) (options, error) {
	opts := options{Tier: "smoke", MaxTurns: 8, Timeout: 20 * time.Minute}
	set := flag.NewFlagSet("live-test", flag.ContinueOnError)
	set.SetOutput(io.Discard)
	var candidates, tests multiValue
	set.BoolVar(&opts.Changed, "changed", false, "check supported harnesses whose versions changed")
	set.StringVar(&opts.State, "state", "", "version state file for --changed")
	set.Var(&candidates, "candidate", "experimental harness to include (repeatable)")
	set.Var(&tests, "test", "run only this exact test name from the selection (repeatable)")
	set.StringVar(&opts.Tier, "tier", opts.Tier, "smoke or extended (extended includes smoke)")
	set.BoolVar(&opts.Yes, "yes", false, "allow fault-injection rows")
	set.BoolVar(&opts.DryRun, "dry-run", false, "print the plan without running")
	set.IntVar(&opts.MaxTurns, "max-turns", opts.MaxTurns, "refuse when declared turn estimates exceed this")
	set.DurationVar(&opts.Timeout, "timeout", opts.Timeout, "go test timeout per row")
	// Allow harness names before or after flags.
	var positional []string
	for len(args) > 0 {
		if err := set.Parse(args); err != nil {
			return options{}, err
		}
		args = set.Args()
		if len(args) > 0 {
			positional = append(positional, args[0])
			args = args[1:]
		}
	}
	opts.Harnesses, opts.Candidates, opts.Tests = positional, candidates, tests
	if opts.Changed {
		if len(positional) > 0 {
			return options{}, fmt.Errorf("--changed does not accept harness %q", positional[0])
		}
		var incompatible string
		set.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "candidate", "test", "tier", "yes":
				if incompatible == "" {
					incompatible = f.Name
				}
			}
		})
		if incompatible != "" {
			return options{}, fmt.Errorf("--changed does not accept --%s", incompatible)
		}
		if opts.State == "" {
			return options{}, errors.New("--changed requires --state PATH")
		}
		parent := filepath.Dir(opts.State)
		info, err := os.Stat(parent)
		if err != nil {
			return options{}, fmt.Errorf("--state parent: %w", err)
		}
		if !info.IsDir() {
			return options{}, fmt.Errorf("--state parent %q is not a directory", parent)
		}
	} else if opts.State != "" {
		return options{}, errors.New("--state requires --changed")
	} else if len(opts.Harnesses) == 0 && len(opts.Candidates) == 0 {
		return options{}, errors.New("name at least one harness or --candidate")
	}
	if opts.Tier != "smoke" && opts.Tier != "extended" {
		return options{}, fmt.Errorf("--tier must be smoke or extended, not %q", opts.Tier)
	}
	if opts.MaxTurns < 0 {
		return options{}, errors.New("--max-turns must not be negative")
	}
	return opts, nil
}

type multiValue []string

func (values *multiValue) String() string { return strings.Join(*values, ",") }
func (values *multiValue) Set(value string) error {
	*values = append(*values, value)
	return nil
}

func loadManifest(path string) ([]row, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return parseManifest(file)
}

func parseManifest(reader io.Reader) ([]row, error) {
	var rows []row
	seen := map[string]bool{}
	scanner := bufio.NewScanner(reader)
	line := 0
	for scanner.Scan() {
		line++
		text := scanner.Text()
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		fields := strings.Split(text, "\t")
		if len(fields) != 11 {
			return nil, fmt.Errorf("manifest line %d: want 11 tab-separated fields, got %d", line, len(fields))
		}
		turns, err := strconv.Atoi(fields[5])
		if err != nil || turns < 0 {
			return nil, fmt.Errorf("manifest line %d: invalid turns %q", line, fields[5])
		}
		r := row{Harness: fields[0], Class: fields[1], Tier: fields[2], Status: fields[3],
			FaultInjection: fields[4] == "yes", Turns: turns, Model: fields[6],
			Module: fields[7], Package: fields[8], Test: fields[9]}
		switch {
		case r.Class != "supported" && r.Class != "candidate":
			return nil, fmt.Errorf("manifest line %d: class %q", line, r.Class)
		case r.Tier != "smoke" && r.Tier != "extended":
			return nil, fmt.Errorf("manifest line %d: tier %q", line, r.Tier)
		case r.Status != "runnable" && !strings.HasPrefix(r.Status, "excluded:"):
			return nil, fmt.Errorf("manifest line %d: status %q", line, r.Status)
		case fields[4] != "yes" && fields[4] != "no":
			return nil, fmt.Errorf("manifest line %d: fault_injection %q", line, fields[4])
		case !strings.HasPrefix(r.Test, "Test"):
			return nil, fmt.Errorf("manifest line %d: test %q", line, r.Test)
		case seen[r.Package+" "+r.Module+" "+r.Test]:
			return nil, fmt.Errorf("manifest line %d: duplicate row for %s", line, r.Test)
		}
		seen[r.Package+" "+r.Module+" "+r.Test] = true
		for _, pair := range strings.Split(fields[10], ";") {
			key, value, ok := strings.Cut(pair, "=")
			if !ok || key == "" {
				return nil, fmt.Errorf("manifest line %d: gate %q", line, pair)
			}
			r.Gates = append(r.Gates, gate{key, value})
		}
		rows = append(rows, r)
	}
	return rows, scanner.Err()
}

// selectRows applies harness/candidate/tier selection. Excluded rows are
// returned separately so the caller can list them without running them.
func selectRows(rows []row, opts options) (selected, excluded []row, err error) {
	want := map[string]string{}
	for _, name := range opts.Harnesses {
		want[name] = "supported"
	}
	for _, name := range opts.Candidates {
		want[name] = "candidate"
	}
	known := map[string]string{}
	for _, r := range rows {
		known[r.Harness] = r.Class
	}
	for name, class := range want {
		actual, ok := known[name]
		if !ok {
			return nil, nil, fmt.Errorf("unknown harness %q", name)
		}
		if actual != class {
			if class == "supported" {
				return nil, nil, fmt.Errorf("%q is a candidate; select it with --candidate", name)
			}
			return nil, nil, fmt.Errorf("%q is a supported harness; name it without --candidate", name)
		}
	}
	for _, r := range rows {
		if _, ok := want[r.Harness]; !ok || (opts.Tier == "smoke" && r.Tier != "smoke") {
			continue
		}
		if r.Status != "runnable" {
			excluded = append(excluded, r)
			continue
		}
		selected = append(selected, r)
	}
	if len(opts.Tests) > 0 {
		// An exact selection never widens: every named test must be a
		// runnable row of the chosen harnesses and tier.
		named := map[string]bool{}
		for _, name := range opts.Tests {
			named[name] = false
		}
		narrowed := selected[:0]
		for _, r := range selected {
			if _, ok := named[r.Test]; ok {
				named[r.Test] = true
				narrowed = append(narrowed, r)
			}
		}
		for name, found := range named {
			if !found {
				return nil, nil, fmt.Errorf("test %q is not a runnable row for the selected harnesses and tier", name)
			}
		}
		selected, excluded = narrowed, nil
	}
	return selected, excluded, nil
}

// rowEnvironment clears every inherited live gate, then sets this row's gates.
// Explicit model/effort overrides the caller set for this row are preserved.
func rowEnvironment(inherited []string, r row) (env []string, overrides []string) {
	values := map[string]string{}
	var order []string
	for _, entry := range inherited {
		key, value, _ := strings.Cut(entry, "=")
		if _, ok := values[key]; !ok {
			order = append(order, key)
		}
		values[key] = value
	}
	rowGate := map[string]bool{}
	for _, g := range r.Gates {
		rowGate[g.Key] = true
	}
	for _, g := range r.Gates {
		if isOverridable(g.Key) {
			if current, ok := values[g.Key]; ok && current != "" {
				overrides = append(overrides, g.Key+"="+current)
				continue
			}
			if g.Value == "" {
				continue // Optional input: the test's own default applies.
			}
		}
		if _, ok := values[g.Key]; !ok {
			order = append(order, g.Key)
		}
		values[g.Key] = g.Value
	}
	for _, key := range order {
		if liveGatePattern.MatchString(key) && !rowGate[key] {
			continue // An unrelated inherited gate could activate another case.
		}
		env = append(env, key+"="+values[key])
	}
	env = append(env, "GOWORK=off")
	sort.Strings(overrides)
	return env, overrides
}

func optionalInputs(r row) []string {
	var keys []string
	for _, g := range r.Gates {
		if isOverridable(g.Key) && g.Value == "" {
			keys = append(keys, g.Key)
		}
	}
	return keys
}

// callerSuppliedGates are the exact non-model gate keys a caller may supply. Each
// is listed deliberately; arbitrary environment fields are never preserved.
var callerSuppliedGates = map[string]bool{
	// A folder the owner trusted in Claude, for background-session rows.
	"TEAMUP_CLAUDE_TRUSTED_DIR": true,
}

func isOverridable(key string) bool {
	return strings.Contains(key, "MODEL") || strings.Contains(key, "EFFORT") || callerSuppliedGates[key]
}

func run(out io.Writer, root, logDir string, rows []row, opts options, inherited []string, execute execFunc) int {
	selected, excluded, err := selectRows(rows, opts)
	if err != nil {
		fmt.Fprintln(out, "live-test:", err)
		return 2
	}
	printExcluded(out, excluded)
	if len(selected) == 0 {
		fmt.Fprintln(out, "live-test: no runnable rows selected")
		return 2
	}
	_, code := runRows(out, root, logDir, selected, opts, inherited, execute)
	return code
}

func printExcluded(out io.Writer, excluded []row) {
	for _, r := range excluded {
		fmt.Fprintf(out, "excluded  %-10s %s (%s)\n", r.Harness, r.Test, strings.TrimPrefix(r.Status, "excluded:"))
	}
}

func runRows(out io.Writer, root, logDir string, selected []row, opts options, inherited []string, execute execFunc) (failedHarnesses map[string]bool, code int) {
	turns, faulty := 0, false
	for _, r := range selected {
		if r.Turns > math.MaxInt-turns {
			fmt.Fprintln(out, "live-test: declared turn estimate exceeds the largest supported total; refusing")
			return nil, 2
		}
		turns += r.Turns
		faulty = faulty || r.FaultInjection
	}
	fmt.Fprintf(out, "Selected %d rows; declared turn estimate %d (an estimate, not an enforced spend cap).\n", len(selected), turns)
	for _, r := range selected {
		env, overrides := rowEnvironment(inherited, r)
		fault := ""
		if r.FaultInjection {
			fault = " [fault injection]"
		}
		var modelOverrides, inputs []string
		for _, override := range overrides {
			if callerSuppliedGates[strings.SplitN(override, "=", 2)[0]] {
				inputs = append(inputs, override)
			} else {
				modelOverrides = append(modelOverrides, override)
			}
		}
		model := r.Model
		if len(modelOverrides) > 0 {
			model = strings.Join(modelOverrides, " ") + " (override)"
		} else if keys := optionalInputs(r); len(keys) > 0 {
			var modelKeys []string
			for _, key := range keys {
				if !callerSuppliedGates[key] {
					modelKeys = append(modelKeys, key)
				}
			}
			if len(modelKeys) > 0 {
				model += " (test default; override with " + strings.Join(modelKeys, ", ") + ")"
			}
		}
		if len(inputs) > 0 {
			fault += " inputs=" + strings.Join(inputs, " ")
		}
		fmt.Fprintf(out, "  %-10s %-8s turns=%d model=%s%s\n    (cd %s && %s go %s)\n", r.Harness, r.Tier, r.Turns, model, fault,
			r.Module, strings.Join(gateAssignments(env, r), " "), strings.Join(testArgs(r, opts.Timeout), " "))
	}
	if turns > opts.MaxTurns {
		fmt.Fprintf(out, "live-test: declared turns %d exceed --max-turns %d; refusing\n", turns, opts.MaxTurns)
		return nil, 2
	}
	if faulty && !opts.Yes {
		fmt.Fprintln(out, "live-test: selection includes fault-injection rows; pass --yes to run them")
		return nil, 2
	}
	if opts.DryRun {
		fmt.Fprintln(out, "Dry run: nothing executed.")
		return nil, 0
	}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		fmt.Fprintln(out, "live-test:", err)
		return nil, 2
	}
	failed := 0
	failedHarnesses = make(map[string]bool)
	fmt.Fprintln(out, "Results:")
	for _, r := range selected {
		env, _ := rowEnvironment(inherited, r)
		started := time.Now()
		events, execErr := execute(filepath.Join(root, r.Module), env, testArgs(r, opts.Timeout))
		logPath := filepath.Join(logDir, r.Harness+"-"+r.Test+".jsonl")
		logNote := "log=" + logPath
		if err := os.WriteFile(logPath, events, 0o600); err != nil {
			logNote = "log not saved: " + err.Error()
		}
		result := outcome(events, r.Test)
		// A pass event is not enough: TestMain, cleanup or the process may still fail.
		if result == "pass" && execErr != nil {
			result = "fail: process exited with " + execErr.Error()
		} else if result == "missing" && execErr != nil {
			result = "error: " + execErr.Error()
		}
		if result != "pass" {
			failed++
			failedHarnesses[r.Harness] = true
		}
		fmt.Fprintf(out, "  %-6s %-10s %s (%s) %s\n", strings.ToUpper(firstWord(result)), r.Harness, r.Test,
			time.Since(started).Round(time.Second), logNote)
		if strings.Contains(result, ":") {
			fmt.Fprintf(out, "         %s\n", result)
		}
	}
	if failed > 0 {
		fmt.Fprintf(out, "%d of %d rows did not pass.\n", failed, len(selected))
		return failedHarnesses, 1
	}
	fmt.Fprintf(out, "All %d rows passed.\n", len(selected))
	return nil, 0
}

func firstWord(value string) string {
	word, _, _ := strings.Cut(value, ":")
	return word
}

func gateAssignments(env []string, r row) []string {
	var out []string
	for _, g := range r.Gates {
		for _, entry := range env {
			if strings.HasPrefix(entry, g.Key+"=") {
				out = append(out, entry)
			}
		}
	}
	return append(out, "GOWORK=off")
}

func testArgs(r row, timeout time.Duration) []string {
	return []string{"test", "-json", "-run", "^" + r.Test + "$", "-count=1", "-timeout", timeout.String(), r.Package}
}

// outcome reports pass only for a pass event of exactly this test. Skips,
// zero matched tests and missing events are not passes.
func outcome(events []byte, test string) string {
	result := "missing"
	decoder := json.NewDecoder(bytes.NewReader(events))
	for {
		var event struct{ Action, Test string }
		if err := decoder.Decode(&event); err != nil {
			break
		}
		if event.Test != test {
			continue
		}
		switch event.Action {
		case "pass", "fail", "skip":
			result = event.Action
		}
	}
	return result
}

func goTest(dir string, env []string, args []string) ([]byte, error) {
	command := exec.Command("go", args...)
	command.Dir, command.Env = dir, env
	var stdout bytes.Buffer
	command.Stdout, command.Stderr = &stdout, os.Stderr
	err := command.Run()
	return stdout.Bytes(), err
}
