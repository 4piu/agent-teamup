package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins"
	tea "github.com/charmbracelet/bubbletea"
)

func TestMenuPluginNamesOriginsAndUpdateControl(t *testing.T) {
	m := menuFixture(t)
	m.tab = pluginsTab
	m.data.plugins = []plugins.PluginStatus{
		{PluginID: plugins.SessionManagerPluginID, DisplayName: "Teamup Session Manager", Enabled: true, ObservedVersion: "1.0.0", SourceKind: "dir"},
		{PluginID: "teamup.webui", ComponentKind: plugins.ComponentClient, ObservedVersion: "1.0.0", SourceKind: "release"},
	}
	m.data.room.Updates = []updateNotice{{Part: "teamup.webui", Installed: "1.0.0", Newest: "2.0.0"}, {Part: plugins.SessionManagerPluginID, Installed: "1.0.0", Newest: "2.0.0"}}
	if got := menuRow(t, m, plugins.SessionManagerPluginID); got.name != "Agent manager" || got.value != "Enabled · Stopped  1.0.0  Built from source" || got.alternate != nil {
		t.Fatalf("source plugin row: %#v", got)
	}
	m.selectRow("teamup.webui")
	menuSpecial(m, tea.KeyDown)
	if !m.alternate || *m.selection() != "teamup.webui" {
		t.Fatal("update must be a separate selection on the same row")
	}
	menuSpecial(m, tea.KeyEnter)
	if !slices.Equal(m.command.args, []string{"install", "webui@2.0.0"}) || m.command.result != "Web UI updated to 2.0.0." {
		t.Fatalf("update command: %#v", m.command)
	}
	m.cancel()
}

func TestMenuDiagnosticsCreatesPrivateReport(t *testing.T) {
	m := menuFixture(t)
	m.executable = testCommand(t, commandFixture{Default: "report body\n"})
	m.tab = helpTab
	cmd := menuEnter(t, m, "report")
	result := runMenuCommand(t, cmd)
	if result.err != nil {
		t.Fatal(result.err)
	}
	m.Update(result)
	files, err := filepath.Glob(filepath.Join(m.cwd, "teamup-report-????????-??????.txt"))
	if err != nil || len(files) != 1 {
		t.Fatalf("report paths %v: %v", files, err)
	}
	b, err := os.ReadFile(files[0])
	if err != nil || string(b) != "report body\n" {
		t.Fatalf("report content %q: %v", b, err)
	}
	if stat, err := os.Stat(files[0]); err != nil || (runtime.GOOS != "windows" && stat.Mode().Perm() != 0600) {
		t.Fatalf("report mode %v: %v", stat, err)
	}
	menuContains(t, m.View(), "Saved a diagnostics report to", filepath.Base(files[0]))
	if strings.Contains(m.View(), "report body") {
		t.Fatal("report output leaked into menu")
	}
	if err := saveTUIReport(files[0], "overwrite"); err == nil {
		t.Fatal("report overwrote an existing file")
	}
}

func runMenuCommand(t *testing.T, cmd tea.Cmd) tuiCommandResult {
	t.Helper()
	if cmd == nil {
		t.Fatal("missing menu command")
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatal("expected spinner and command")
	}
	result, ok := batch[1]().(tuiCommandResult)
	if !ok {
		t.Fatal("expected command result")
	}
	return result
}

func TestMenuPluginStateExplainsFailureAndDisabledActionAtNarrowWidth(t *testing.T) {
	m := menuFixture(t)
	m.tab = pluginsTab
	m.width, m.height = 60, 20
	m.data.plugins = []plugins.PluginStatus{{
		PluginID: plugins.SessionManagerPluginID, Enabled: true, RuntimeReason: "unexpected_process_exit",
	}}
	menuEnter(t, m, plugins.SessionManagerPluginID)
	m.selectRow("state")
	if got := menuRow(t, m, "state"); got.value != "Enabled · Stopped" ||
		got.meaning != "It stopped after a problem. Restart it to try again; Diagnostics has the details." {
		t.Errorf("State row = %+v", got)
	}
	menuContains(t, m.View(), "It stopped after a problem.", "Diagnostics has the details.")
	m.data.room.State = "not_running"
	m.selectRow("enabled")
	menuContains(t, m.View(), "Start the room first.")
}

func TestMenuPluginRestartRowShowsOneActionArrow(t *testing.T) {
	m := menuFixture(t)
	m.tab = pluginsTab
	m.data.plugins = []plugins.PluginStatus{{
		PluginID: plugins.SessionManagerPluginID, Enabled: true,
	}}
	menuEnter(t, m, plugins.SessionManagerPluginID)

	for _, state := range []string{"running", "not_running"} {
		t.Run(state, func(t *testing.T) {
			m.data.room.State = state
			row := menuRow(t, m, "restart")
			line := m.rowLine(row, false, 16, 60)
			if got := strings.Join(strings.Fields(line), " "); got != "Restart ›" {
				t.Errorf("Restart row = %q, want %q", got, "Restart ›")
			}
		})
	}
}
