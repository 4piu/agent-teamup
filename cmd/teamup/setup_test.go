package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestSetupOptionsAndUsageErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	got, err := parseSetup([]string{"--core", "core@1", "--channel", "dev", "--plugins", "agents,webui", "--connect", "none", "--yes"})
	want := setupOptions{install: []string{"install", "core@1"}, channel: "dev", plugins: []string{"agents", "webui"}, connectors: []string{}, yes: true}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("options = %+v, %v; want %+v", got, err, want)
	}
	for _, tc := range []struct {
		args    []string
		message string
	}{
		{[]string{"--channel", "nightly"}, "--channel must be stable or dev"},
		{[]string{"--channel", ""}, "--channel must be stable or dev"},
		{[]string{"--channel", "stable", "--channel", "dev"}, "usage: " + setupUsage},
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
	want := "– " + labels[0] + " (not chosen)\n✓ " + labels[1] +
		"\n– Connect Claude Code (not chosen)\n– Connect Codex (not chosen)\n" +
		"✓ Connect OpenCode\n✓ Connect Copilot\n– Connect Antigravity (not chosen)\n"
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
		{"", true, true, 1},
		{"", false, false, 1},
		{" Y \n", false, true, 1},
		{"n\n", true, false, 1},
		{"later\n", false, false, 2},
		{"later", true, true, 2},
	} {
		var out bytes.Buffer
		got := askSetupQuestion(bufio.NewReader(strings.NewReader(tc.input)), &out, "Question?", tc.defaultYes)
		if got != tc.want || out.String() != strings.Repeat("Question?\n", tc.count) {
			t.Errorf("%q default %t gave %t and %q", tc.input, tc.defaultYes, got, out.String())
		}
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
		{false, true, true, nil, "✓ Install Web UI\n"},
		{false, true, true, errors.New("release not found"), "✗ Install Web UI: release not found\nSetup stopped here. Run teamup again to continue.\n"},
		{false, true, true, &plugins.PathPermissionError{Folder: "/room with spaces/.teamup"},
			"✗ Install Web UI: /room with spaces/.teamup can be changed by other users on this computer.\n" +
				"Fix it with: chmod go-w /room with spaces/.teamup\nSetup stopped here. Run teamup again to continue.\n"},
		{false, true, true, &plugins.PathPermissionError{Folder: "/room/.teamup", ForeignOwner: true},
			"✗ Install Web UI: /room/.teamup belongs to another user.\nSetup stopped here. Run teamup again to continue.\n"},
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

func TestSetupResolvesFirstCoreOnRequestedChannel(t *testing.T) {
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("[]"))
	}))
	defer source.Close()
	old := http.DefaultTransport
	http.DefaultTransport = source.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = old })
	t.Setenv("TEAMUP_RELEASE_API_BASE", source.URL)
	root := t.TempDir()
	t.Chdir(root)
	selected, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	err = setupCore(selected, setupOptions{channel: "dev"}, false, os.ErrNotExist)
	if err == nil || !strings.Contains(err.Error(), "no dev release for this computer") {
		t.Fatalf("first core lookup returned %v", err)
	}
	if _, err := os.Stat(toolchain.Path(root)); !os.IsNotExist(err) {
		t.Fatalf("failed first core lookup wrote a pin: %v", err)
	}
}

func TestInstallerSetupDoesNotUseAncestorProject(t *testing.T) {
	buildDir := t.TempDir()
	binary := filepath.Join(buildDir, toolchain.ProgramName("teamup-core"))
	buildVersioned(t, "./cmd/teamup-core", binary, "0.1.0")
	localAppData := setInstallFixtureHome(t, t.TempDir())
	if err := os.MkdirAll(localAppData, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	parent, err := project.Init(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(parent.Root)
	if err := installWithChannel([]string{binary}, "stable"); err != nil {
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

	// Ordinary commands still inherit the ancestor project.
	t.Setenv("TEAMUP_INSTALLER_CURRENT_FOLDER", "")
	if selected, err := currentProject(); err != nil || selected.Binding != parent.Binding {
		t.Fatalf("ordinary project resolution returned %+v, %v", selected, err)
	}

	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("[]"))
	}))
	defer source.Close()
	old := http.DefaultTransport
	http.DefaultTransport = source.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = old })
	t.Setenv("TEAMUP_RELEASE_API_BASE", source.URL)
	t.Setenv("TEAMUP_INSTALLER_CURRENT_FOLDER", "1")

	// Abort after setup initializes its chosen folder, without starting a room.
	err = runSetup([]string{"--channel", "dev", "--plugins", "none", "--connect", "none", "--yes"})
	if err == nil || !strings.Contains(err.Error(), "no dev release for this computer") {
		t.Errorf("setup returned %v, want the child core lookup error", err)
	}
	after, err := os.ReadFile(pin)
	if err != nil || !bytes.Equal(before, after) {
		t.Errorf("installer setup changed the ancestor pin: %v", err)
	}
	own, err := project.ReadBinding(filepath.Join(child, ".teamup", "project.json"))
	if err != nil || own.ProjectID == parent.Binding.ProjectID {
		t.Fatalf("installer setup did not create the child binding: %+v, %v", own, err)
	}

	// Install the first core with an explicit channel into the existing binding.
	selected, err := currentProject()
	if err != nil {
		t.Fatal(err)
	}
	options := setupOptions{install: []string{"install", binary}, channel: "dev"}
	if err := setupCore(selected, options, false, os.ErrNotExist); err != nil {
		t.Fatalf("install first child core: %v", err)
	}
	doc, err := toolchain.Read(child)
	if err != nil || doc.Channel != "dev" {
		t.Fatalf("child core pin has channel %q: %v", doc.Channel, err)
	}
}
