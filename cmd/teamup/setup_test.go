package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestSetupOptionsAndUsageErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	got, err := parseSetup([]string{"--core", "core@1", "--plugins", "agents,webui", "--connect", "none", "--yes"})
	want := setupOptions{install: []string{"install", "core@1"}, plugins: []string{"agents", "webui"}, connectors: []string{}, yes: true}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("options = %+v, %v; want %+v", got, err, want)
	}
	for _, tc := range []struct {
		args    []string
		message string
	}{
		{[]string{"--channel", "dev"}, "usage: " + setupUsage},
		{[]string{"--plugins", "agents,agents"}, "usage: " + setupUsage},
		{[]string{"--plugins", "agent"}, "usage: " + setupUsage},
		{[]string{"--plugins", "none,webui"}, "usage: " + setupUsage},
		{[]string{"--plugins", "none", "--plugins", "webui"}, "usage: " + setupUsage},
		{[]string{"--plugins"}, "usage: " + setupUsage},
		{[]string{"--yes", "--yes"}, "usage: " + setupUsage},
		{[]string{"--from", ".", "--core", "core@latest"}, "usage: " + setupUsage},
		{[]string{"--connect", "claude,claude"}, "usage: " + setupUsage},
	} {
		_, err := parseSetup(tc.args)
		if err == nil || err.Error() != tc.message {
			t.Errorf("%q returned %v, want %q", tc.args, err, tc.message)
			continue
		}
		if code := runCommand(append([]string{"setup"}, tc.args...)); code != 2 {
			t.Errorf("%q exited with %d, want 2", tc.args, code)
		}
	}
}

func TestSetupChecklistDefaultsKeysAndResults(t *testing.T) {
	var options setupOptions
	var result, screen bytes.Buffer
	available := func(string) bool { return true }
	notInstalled := func(string) bool { return false }
	labels := []string{
		"Web UI (the page you use in a browser)",
		"Agent manager (starts and runs agents for you)",
		"Connect Claude Code", "Connect Codex", "Connect OpenCode",
		"Connect Copilot", "Connect Antigravity",
	}
	err := options.choose(&result, true, nil, notInstalled, available, func(rows []setupChoice) error {
		if len(rows) != len(labels) {
			t.Fatalf("rows = %v", rows)
		}
		for i, row := range rows {
			if row.label != labels[i] || !row.selected {
				t.Fatalf("default row %d = %+v", i, row)
			}
		}
		// Up wraps to Antigravity, down wraps to Web UI. Then move with j/k.
		keys := "\x1b[A \x1b[B j  jj k \r"
		return readSetupChecklist(bufio.NewReader(strings.NewReader(keys)), &screen, 80, rows)
	})
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(screen.String(), "\x1b[")
	wantFirst := "Choose what to set up:\r\n"
	for i, label := range labels {
		prefix := "  "
		if i == 0 {
			prefix = "> "
		}
		wantFirst += prefix + "[x] " + label + "\r\n"
	}
	wantFirst += "↑↓ move · Space select · Enter confirm"
	if first != wantFirst || !strings.HasSuffix(screen.String(), "\r\x1b[J") {
		t.Errorf("checklist screen = %q", screen.String())
	}
	want := "– " + labels[0] + " (not chosen)\n√ " + labels[1] +
		"\n– Connect Claude Code (not chosen)\n– Connect Codex (not chosen)\n" +
		"√ Connect OpenCode\n√ Connect Copilot\n– Connect Antigravity (not chosen)\n"
	if result.String() != want || !slices.Equal(options.plugins, []string{"agents"}) ||
		!slices.Equal(options.connectors, []string{"opencode", "copilot"}) {
		t.Errorf("result = %q, choices = %+v", result.String(), options)
	}
}

func TestSetupChecklistFiltersInstalledAndUnavailableRows(t *testing.T) {
	var options setupOptions
	pin := map[string]toolchain.Plugin{"teamup.webui": {}}
	installed := func(id string) bool { return id == "codex" }
	onPath := func(id string) bool { return id != "copilot" }
	var out bytes.Buffer
	err := options.choose(&out, true, pin, installed, onPath, func(rows []setupChoice) error {
		var labels []string
		for _, row := range rows {
			labels = append(labels, row.label)
		}
		if want := []string{"Agent manager (starts and runs agents for you)", "Connect Claude Code", "Connect OpenCode", "Connect Antigravity"}; !slices.Equal(labels, want) {
			t.Fatalf("rows = %q, want %q", labels, want)
		}
		for i := range rows {
			rows[i].selected = false
		}
		return nil
	})
	if err != nil || !slices.Equal(options.plugins, []string{"webui"}) || !slices.Equal(options.connectors, []string{"codex"}) {
		t.Fatalf("choices = %+v, err = %v", options, err)
	}
}

func TestSetupChecklistOnlyAsksForUnspecifiedCategory(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		labels []string
	}{
		{[]string{"--plugins", "none"}, []string{"Connect Claude Code"}},
		{[]string{"--connect", "none"}, []string{"Web UI (the page you use in a browser)", "Agent manager (starts and runs agents for you)"}},
	} {
		options, err := parseSetup(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		err = options.choose(&bytes.Buffer{}, true, nil, func(string) bool { return false }, func(id string) bool { return id == "claude" }, func(rows []setupChoice) error {
			calls++
			var labels []string
			for _, row := range rows {
				labels = append(labels, row.label)
			}
			if !slices.Equal(labels, tc.labels) {
				t.Errorf("rows = %q, want %q", labels, tc.labels)
			}
			return nil
		})
		if err != nil || calls != 1 {
			t.Fatalf("checklist ran %d times, err = %v", calls, err)
		}
	}
}

func TestSetupDefaultsAndExplicitChoicesDoNotPrompt(t *testing.T) {
	for _, tc := range []struct {
		name                string
		args                []string
		interactive         bool
		pin                 map[string]toolchain.Plugin
		plugins, connectors []string
	}{
		{"yes", []string{"--yes"}, true, nil, []string{"webui", "agents"}, []string{"claude", "copilot"}},
		{"without terminal", nil, false, nil, []string{"webui", "agents"}, []string{"claude", "copilot"}},
		{"explicit", []string{"--plugins", "none", "--connect", "antigravity"}, true, nil, nil, []string{"antigravity"}},
		{"all installed", nil, true, map[string]toolchain.Plugin{"teamup.webui": {}, "teamup.session-manager": {}}, []string{"webui", "agents"}, []string{"claude", "copilot"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options, err := parseSetup(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err = options.choose(&out, tc.interactive, tc.pin,
				func(string) bool { return tc.pin != nil }, func(id string) bool { return id == "claude" || id == "copilot" },
				func([]setupChoice) error {
					t.Fatal("unexpected checklist")
					return nil
				})
			if err != nil || out.Len() != 0 || !slices.Equal(options.plugins, tc.plugins) || !slices.Equal(options.connectors, tc.connectors) {
				t.Fatalf("questions %q, choices %+v, err = %v", out.String(), options, err)
			}
		})
	}
}

func TestSetupChecklistCancelsOnEndOfInput(t *testing.T) {
	var options setupOptions
	var result, screen bytes.Buffer
	err := options.choose(&result, true, nil, func(string) bool { return false }, func(string) bool { return false }, func(rows []setupChoice) error {
		return readSetupChecklist(bufio.NewReader(strings.NewReader(" ")), &screen, 80, rows)
	})
	if !errors.Is(err, errSetupCancelled) || result.Len() != 0 || options.plugins != nil ||
		!strings.HasSuffix(screen.String(), "\r\x1b[J") {
		t.Fatalf("EOF: err = %v, result = %q, choices = %+v, screen = %q", err, result.String(), options, screen.String())
	}
}

func TestSetupQuestionDefaultAndAnswers(t *testing.T) {
	for _, tc := range []struct {
		input            string
		defaultYes, want bool
		count            int
	}{
		{"\n", true, true, 1},
		{"\n", false, false, 1},
		{"", true, false, 1},
		{"", false, false, 1},
		{" Y \n", false, true, 1},
		{"n\n", true, false, 1},
		{"later\n", false, false, 2},
		{"later\n", true, false, 2},
		{"later", true, false, 1},
	} {
		var out bytes.Buffer
		got := askSetupQuestion(bufio.NewReader(strings.NewReader(tc.input)), &out, "Question?", tc.defaultYes)
		if got != tc.want || out.String() != strings.Repeat("Question?\n", tc.count) {
			t.Errorf("%q default %t gave %t and %q", tc.input, tc.defaultYes, got, out.String())
		}
	}
}

func TestSetupDeclineLeavesThePinnedReleaseAlone(t *testing.T) {
	useTestConfig(t)
	selected := webTestProject(t)
	originalVersion := buildinfo.Version
	buildinfo.Version = "0.3.1"
	t.Cleanup(func() { buildinfo.Version = originalVersion })

	identity := buildinfo.Current()
	identity.Version = "0.3.0"
	version, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	core := corePath(selected.Root)
	copyTestCommand(t, core, commandFixture{Default: string(version)})
	digest, err := toolchain.SHA256File(core)
	if err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Create(selected.Root, toolchain.Document{
		FormatVersion: toolchain.FormatVersion,
		Platform:      toolchain.Platform,
		Core: toolchain.Core{
			Source: "local", SourceRef: core, Version: identity.Version,
			Commit: identity.Commit, BuildTime: identity.BuildTime, ExecutableSHA256: digest,
		},
	}); err != nil {
		t.Fatal(err)
	}
	pin := toolchain.Path(selected.Root)
	before, err := os.ReadFile(pin)
	if err != nil {
		t.Fatal(err)
	}

	var requests atomic.Int32
	var unavailable atomic.Bool
	unavailable.Store(true)
	t.Setenv("TEAMUP_RELEASE_API_BASE", releaseSource(t, &requests, &unavailable, buildinfo.Version))

	for _, answer := range []struct{ name, input string }{
		{"no", "n\n"},
		{"end of input", ""},
	} {
		t.Run(answer.name, func(t *testing.T) {
			requests.Store(0)
			input := bufio.NewReader(strings.NewReader(answer.input))
			if ready, err := runSetupWithInput([]string{"--plugins", "none", "--connect", "none"}, input, true); err != nil || ready {
				t.Fatalf("setup returned room ready = %t, error = %v", ready, err)
			}
			if got := requests.Load(); got != 0 {
				t.Errorf("declining to start made %d release requests", got)
			}
			if after, err := os.ReadFile(pin); err != nil || !bytes.Equal(before, after) {
				t.Errorf("declining to start changed the pinned release: %v", err)
			}
		})
	}
}

func TestSetupPluginSteps(t *testing.T) {
	for _, tc := range []struct {
		installed, chosen, run bool
		failure                error
		line                   string
	}{
		{true, true, false, nil, "– Install Web UI (already done)\n"},
		{false, false, false, nil, "– Install Web UI (skipped)\n"},
		{false, true, true, nil, "√ Install Web UI\n"},
		{false, true, true, errors.New("release not found"), "× Install Web UI: release not found\nSetup stopped here. Run teamup again to continue.\n"},
	} {
		var out bytes.Buffer
		var argv []string
		err := runSetupPlugin(&out, "Install Web UI", "webui", tc.installed, tc.chosen, func(args ...string) error {
			argv = args
			return tc.failure
		})
		var stepFailure setupFailure
		if out.String() != tc.line || errors.As(err, &stepFailure) != (tc.failure != nil) ||
			(tc.run && !slices.Equal(argv, []string{"install", "webui@latest"})) || (!tc.run && argv != nil) {
			t.Errorf("step gave %q, argv %q, error %v", out.String(), argv, err)
		}
	}
}

func TestSetupFolderFailureWords(t *testing.T) {
	for _, tc := range []struct {
		name   string
		step   string
		err    error
		reason string
	}{
		{
			name: "permission refusal",
			step: "Set up this folder",
			err: &project.InvalidError{Path: "project", Err: &fs.PathError{
				Op: "mkdir", Path: "project/.teamup", Err: fs.ErrPermission,
			}},
			reason: "can't write in project/.teamup (permission denied)",
		},
		{
			name:   "another filesystem failure",
			step:   "Set up this folder",
			err:    &fs.PathError{Op: "open", Path: "project file", Err: errors.New("no space left on device")},
			reason: "can't use project file (no space left on device)",
		},
		{
			name:   "conflicting setups",
			step:   "Set up this folder",
			err:    fmt.Errorf("discover: %w", &project.ConflictError{FirstPath: "first path", SecondPath: "second path"}),
			reason: "two Teamup setups apply here: first path and second path. Remove the one you don't use",
		},
		{
			name:   "other error joins whitespace",
			step:   "Set up this folder",
			err:    errors.New("project: folder\n\tname is invalid"),
			reason: "folder name is invalid",
		},
		{
			name:   "another step keeps its reason",
			step:   "Install Teamup",
			err:    errors.New("project: release not found"),
			reason: "project: release not found",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := printSetupResult(&out, tc.step, false, tc.err)
			want := "× " + tc.step + ": " + tc.reason + "\nSetup stopped here. Run teamup again to continue.\n"
			if out.String() != want {
				t.Errorf("output = %q, want %q", out.String(), want)
			}
			if failure, ok := err.(setupFailure); !ok || failure.error != tc.err {
				t.Errorf("error = %v, want setupFailure carrying %v", err, tc.err)
			}
		})
	}
}

func TestSetupAndInitWriteBuiltInRoomInstructionsOnce(t *testing.T) {
	buildDir := t.TempDir()
	core := filepath.Join(buildDir, toolchain.ProgramName("teamup-core"))
	launcher := filepath.Join(buildDir, toolchain.ProgramName("teamup"))
	buildVersioned(t, "./cmd/teamup-core", core, "0.1.0")
	buildVersioned(t, "./cmd/teamup", launcher, "0.1.0")
	localAppData := setInstallFixtureHome(t, t.TempDir())
	useTestConfig(t)
	if err := os.MkdirAll(localAppData, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"setup", "--yes", "--core", core, "--plugins", "none", "--connect", "none"},
		{"init"},
	} {
		t.Run(args[0], func(t *testing.T) {
			root := t.TempDir()
			run := func(args ...string) {
				t.Helper()
				command := exec.Command(launcher, args...)
				command.Dir = root
				if output, err := command.CombinedOutput(); err != nil {
					t.Fatalf("teamup %v: %v\n%s", args, err, output)
				}
			}
			file := filepath.Join(root, ".teamup", "config", "instructions", "room.md")
			run(args...)
			if args[0] == "setup" {
				t.Cleanup(func() { run("stop", "--force") })
			}
			if data, err := os.ReadFile(file); err != nil || string(data) != configprovider.BuiltInRoomInstructions {
				t.Fatalf("new room instructions = %q, %v", data, err)
			}
			const custom = "Use our team's room rules.\n"
			if err := os.WriteFile(file, []byte(custom), 0o600); err != nil {
				t.Fatal(err)
			}
			run(args...)
			if data, err := os.ReadFile(file); err != nil || string(data) != custom {
				t.Fatalf("existing room instructions = %q, %v", data, err)
			}
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			run(args...)
			if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("existing room should still have no instructions: %v", err)
			}
		})
	}
}

func TestInitRetriesRoomInstructionsAfterWriteFailure(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, ".teamup")
	settings := filepath.Join(stateDir, "config")
	for _, dir := range []string{stateDir, settings} {
		if err := project.MakePrivateDirectoryIfAbsent(dir); err != nil {
			t.Fatal(err)
		}
	}
	instructions := filepath.Join(settings, "instructions")
	if err := os.WriteFile(instructions, []byte("obstruction"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"init", root}); err == nil {
		t.Fatal("init succeeded with an obstructed instructions directory")
	}
	if _, err := os.Lstat(filepath.Join(stateDir, "project.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed init should leave the binding unpublished: %v", err)
	}
	if err := os.Remove(instructions); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"init", root}); err != nil {
		t.Fatalf("retry init: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(instructions, "room.md")); err != nil || string(data) != configprovider.BuiltInRoomInstructions {
		t.Fatalf("room instructions after retry = %q, %v", data, err)
	}
}

func TestInstallerSetupDoesNotUseAncestorProject(t *testing.T) {
	buildDir := t.TempDir()
	binary := filepath.Join(buildDir, toolchain.ProgramName("teamup-core"))
	manager := filepath.Join(buildDir, toolchain.ProgramName("teamup"))
	buildVersioned(t, "./cmd/teamup-core", binary, "0.1.0")
	buildVersioned(t, "./cmd/teamup", manager, "0.1.0")
	localAppData := setInstallFixtureHome(t, t.TempDir())
	useTestConfig(t)
	if err := os.MkdirAll(localAppData, 0o700); err != nil {
		t.Fatal(err)
	}
	parent, err := project.Init(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(parent.Root)
	if err := runInstall([]string{binary}); err != nil {
		t.Fatalf("seed parent core: %v", err)
	}
	pin := toolchain.Path(parent.Root)
	before, err := os.ReadFile(pin)
	if err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(parent.Root, "child")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(child)
	t.Setenv("TEAMUP_INSTALLER_CURRENT_FOLDER", "")
	if selected, err := currentProject(); err != nil || selected.Binding != parent.Binding {
		t.Fatalf("ordinary project resolution returned %+v, %v", selected, err)
	}

	t.Setenv("TEAMUP_INSTALLER_CURRENT_FOLDER", "1")
	command := exec.CommandContext(t.Context(), manager, "setup", "--core", binary, "--plugins", "none", "--connect", "none", "--yes")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("setup in child: %v\n%s", err, output)
	}
	t.Cleanup(func() {
		stop := exec.Command(manager, "stop", "--force")
		stop.Dir = child
		if output, err := stop.CombinedOutput(); err != nil {
			t.Errorf("stop fixture room: %v\n%s", err, output)
		}
	})
	after, err := os.ReadFile(pin)
	if err != nil || !bytes.Equal(before, after) {
		t.Errorf("installer setup changed the ancestor pin: %v", err)
	}
	own, err := project.ReadBinding(filepath.Join(child, ".teamup", "project.json"))
	if err != nil || own.ProjectID == parent.Binding.ProjectID {
		t.Fatalf("installer setup did not create the child binding: %+v, %v", own, err)
	}
	doc, err := toolchain.Read(child)
	if err != nil || doc.Core.Version != "0.1.0" {
		t.Fatalf("child core pin: %+v, %v", doc.Core, err)
	}
}
