package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins"
	tea "github.com/charmbracelet/bubbletea"
)

func TestMenuActionsRunExactArgumentsWithoutTerminal(t *testing.T) {
	tests := []struct {
		name   string
		tab    tuiTab
		row    string
		change func(*tuiModel)
		keys   []tea.KeyType
		want   []string
		result string
	}{
		{"start room", roomTab, "room", func(m *tuiModel) { m.data.room.State = "not_running" }, nil, []string{"start"}, "Room started."},
		{"stop room", roomTab, "room", nil, nil, []string{"stop"}, "Room stopped."},
		{"start web", roomTab, "web", nil, nil, []string{"web", "start"}, "Web page server started."},
		{"stop web", roomTab, "web", func(m *tuiModel) { m.data.web.State = "running" }, nil, []string{"web", "stop"}, "Web page server stopped."},
		{"start from agents", agentsTab, "start-room", func(m *tuiModel) { m.data.room.State = "not_running" }, nil, []string{"start"}, "Room started."},
		{"choose model", agentsTab, "model", nil, []tea.KeyType{tea.KeyDown, tea.KeyEnter}, []string{"agent", "model", "member", "--model", "two"}, "Changing Helper's model to two…"},
		{"choose effort", agentsTab, "effort", nil, []tea.KeyType{tea.KeyDown, tea.KeyEnter}, []string{"agent", "model", "member", "--model", "one", "--effort", "high"}, "Changing Helper's model to one…"},
		{"pause mail", agentsTab, "messages", nil, nil, []string{"agent", "pause", "member"}, "Messages to Helper paused."},
		{"resume mail", agentsTab, "messages", func(m *tuiModel) { m.data.agents[0].MailPaused = true }, nil, []string{"agent", "resume", "member"}, "Messages to Helper resumed."},
		{"stop agent", agentsTab, "run", nil, nil, []string{"agent", "stop", "member"}, "Stopping Helper…"},
		{"start agent", agentsTab, "run", func(m *tuiModel) { m.data.agents[0].Worker.State = "stopped" }, nil, []string{"agent", "start", "member"}, "Starting Helper…"},
		{"stop task", agentsTab, "stop-task", nil, nil, []string{"agent", "stop-task", "member"}, "Asked Helper to stop its current task."},
		{"clear agent", agentsTab, "clear", nil, []tea.KeyType{tea.KeyRight, tea.KeyEnter}, []string{"agent", "clear", "member"}, "Clearing Helper's conversation…"},
		{"compact agent", agentsTab, "compact", nil, nil, []string{"agent", "compact", "member"}, "Compacting Helper's conversation…"},
		{"remove keeping conversation", agentsTab, "remove", nil, []tea.KeyType{tea.KeyEnter, tea.KeyRight, tea.KeyEnter}, []string{"agent", "remove", "member", "--conversation", "keep", "--yes"}, "Removed Helper."},
		{"remove archiving conversation", agentsTab, "remove", nil, []tea.KeyType{tea.KeyDown, tea.KeyEnter, tea.KeyRight, tea.KeyEnter}, []string{"agent", "remove", "member", "--conversation", "archive", "--yes"}, "Removed Helper."},
		{"remove deleting conversation", agentsTab, "remove", nil, []tea.KeyType{tea.KeyDown, tea.KeyDown, tea.KeyEnter, tea.KeyRight, tea.KeyEnter}, []string{"agent", "remove", "member", "--conversation", "delete", "--yes"}, "Removed Helper."},
		{"create agent", agentsTab, "create", func(m *tuiModel) {
			m.agentID = ""
			m.creation = &tuiCreation{template: "one-codex", model: "two", name: "New Helper", step: tuiCreateName}
		}, nil, []string{"agent", "create", "--template", "one-codex", "--folder", "$project", "--model", "two", "--name", "New Helper"}, "Creating New Helper…"},
		{"flip setting", settingsTab, "on_demand", nil, nil, []string{"config", "set", "on_demand", "true"}, "Saved. Applies at next start."},
		{"edit room name", roomTab, "display_name", func(m *tuiModel) {}, []tea.KeyType{tea.KeyEnter}, []string{"config", "set", "display_name", "Sample room"}, "Saved."},
		{"start web from plugin", pluginsTab, "web", func(m *tuiModel) { m.pluginID = "teamup.webui" }, nil, []string{"web", "start"}, "Web page server started."},
		{"stop web from plugin", pluginsTab, "web", func(m *tuiModel) {
			m.pluginID, m.data.web.State = "teamup.webui", "running"
		}, nil, []string{"web", "stop"}, "Web page server stopped."},
		{"enable agent manager", pluginsTab, "enabled", func(m *tuiModel) {
			m.pluginID, m.data.plugins[1].Enabled = plugins.SessionManagerPluginID, false
		}, nil, []string{"plugin", "enable", plugins.SessionManagerPluginID}, "Agent manager enabled."},
		{"disable agent manager", pluginsTab, "enabled", func(m *tuiModel) {
			m.pluginID = plugins.SessionManagerPluginID
		}, []tea.KeyType{tea.KeyRight, tea.KeyEnter}, []string{"plugin", "disable", plugins.SessionManagerPluginID, "--yes"}, "Agent manager disabled."},
		{"restart agent manager", pluginsTab, "restart", func(m *tuiModel) {
			m.pluginID = plugins.SessionManagerPluginID
		}, []tea.KeyType{tea.KeyRight, tea.KeyEnter}, []string{"plugin", "restart", plugins.SessionManagerPluginID}, "Agent manager restarted."},
		{"update plugin", pluginsTab, "teamup.webui", func(m *tuiModel) { m.alternate = true }, nil, []string{"install", "webui@2.0.0"}, "Web UI updated to 2.0.0."},
		{"update agent manager", pluginsTab, plugins.SessionManagerPluginID, func(m *tuiModel) { m.alternate = true }, nil, []string{"install", "session-manager@2.0.0"}, "Agent manager updated to 2.0.0."},
		{"update teamup", helpTab, "update", menuStopped, []tea.KeyType{tea.KeyRight, tea.KeyEnter}, []string{"update"}, "Updated to 2.0.0. The room uses it when it next starts."},
		{"switch channel", helpTab, "channel", menuStopped, []tea.KeyType{tea.KeyDown, tea.KeyEnter, tea.KeyRight, tea.KeyEnter}, []string{"update", "--channel", "dev"}, "Now on dev. Quit and reopen the menu to use the new version."},
		{"remove project", helpTab, "remove-project", nil, []tea.KeyType{tea.KeyRight, tea.KeyEnter}, []string{"delete", "--yes"}, ""},
	}
	for _, app := range tuiApps {
		tests = append(tests, struct {
			name   string
			tab    tuiTab
			row    string
			change func(*tuiModel)
			keys   []tea.KeyType
			want   []string
			result string
		}{"connect " + app.name, agentsTab, app.id, func(m *tuiModel) { m.agentID = ""; m.connecting = true }, nil, []string{"connector", app.id, "install"}, "Connected " + app.name + "."})
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := menuFixture(t)
			m.executable = testCommand(t, commandFixture{ReportInvocation: true})
			m.tab = test.tab
			menuAgentFixture(m)
			if test.tab == agentsTab {
				m.agentID = "member"
			}
			m.data.config = menuConfigFixture(t)
			m.data.plugins = []plugins.PluginStatus{{PluginID: "teamup.webui", ComponentKind: plugins.ComponentClient}, {PluginID: plugins.SessionManagerPluginID, Enabled: true}}
			m.data.version.Manager.Channel = "stable"
			m.data.version.Manager.Version = "1.0.0"
			m.data.room.Updates = []updateNotice{{Part: "teamup", Installed: "1.0.0", Newest: "2.0.0"}, {Part: "teamup.webui", Newest: "2.0.0"}, {Part: plugins.SessionManagerPluginID, Newest: "2.0.0"}}
			if strings.HasPrefix(test.name, "connect ") {
				path := filepath.Join(t.TempDir(), programName(test.row))
				if test.row == "antigravity" {
					path = filepath.Join(filepath.Dir(path), programName("agy"))
				}
				if err := os.WriteFile(path, []byte("fixture"), 0700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", filepath.Dir(path))
			}
			if test.change != nil {
				test.change(m)
			}
			cmd := menuEnter(t, m, test.row)
			if len(test.keys) > 0 && m.cancel != nil {
				t.Fatal("child ran before input or consent")
			}
			for _, key := range test.keys {
				cmd = menuSpecial(m, key)
			}
			if m.cancel == nil {
				t.Fatal("no action started")
			}
			t.Cleanup(m.cancel)
			before := m.View()
			result := runMenuCommand(t, cmd)
			if result.err != nil {
				t.Fatalf("child failed: %v, stderr: %s", result.err, result.stderr)
			}
			var invocation commandInvocation
			if err := json.Unmarshal([]byte(result.output), &invocation); err != nil {
				t.Fatalf("decode child report: %v", err)
			}
			want := slices.Clone(test.want)
			for i, arg := range want {
				if arg == "$project" {
					want[i] = m.cwd
				}
			}
			path, err := filepath.EvalSymlinks(m.cwd)
			if err != nil {
				t.Fatal(err)
			}
			gotPath, err := filepath.EvalSymlinks(invocation.Directory)
			if err != nil || invocation.Terminal || gotPath != path || !slices.Equal(invocation.Args, want) {
				t.Fatalf("child got: %+v, want argv %q from %s: %v", invocation, want, path, err)
			}
			for _, secret := range []string{m.executable, strings.Join(want, " "), result.output} {
				if strings.Contains(before, secret) && secret != "start" && secret != "stop" && secret != "update" {
					t.Fatalf("pending action leaked %q", secret)
				}
			}
			if want[0] == "config" {
				m.executable = menuConfigCommand(t, m.data.config)
			}
			_, next := m.Update(result)
			if want[0] == "config" {
				if next == nil {
					t.Fatal("save didn't request a fresh snapshot")
				}
				_, next = m.Update(next())
			}
			if m.result != test.result {
				t.Fatalf("result %q, want %q", m.result, test.result)
			}
			if test.name == "remove project" && (next == nil || !m.destroyed) {
				t.Fatal("successful removal didn't quit")
			}
		})
	}
}

func menuStopped(m *tuiModel) { m.data.room.State = "not_running" }

func TestMenuUpdateRestoresRoom(t *testing.T) {
	for _, test := range []struct {
		name, fail, reason, notice    string
		running, web, cancelAfterStop bool
		want                          []string
	}{
		{name: "stopped", want: []string{"update --channel dev"}},
		{name: "running", running: true, want: []string{"stop", "update --channel dev", "start"}},
		{name: "stop fails", running: true, fail: "stop", reason: "stop refused", want: []string{"stop", "start"}},
		{name: "update and restart fail", running: true, fail: "update --channel dev", reason: "update --channel dev refused", want: []string{"stop", "update --channel dev", "start"}},
		{name: "restart fails", running: true, fail: "start", reason: "start refused", want: []string{"stop", "update --channel dev", "start"}},
		{name: "running with page server", running: true, web: true, notice: " Reload the web page to use it.", want: []string{"web stop", "stop", "update --channel dev", "start", "web start --listen [::1]:44581"}},
		{name: "stopped with page server", web: true, notice: " Restart the web page server to load the new page.", want: []string{"update --channel dev"}},
		{name: "page stop fails", running: true, web: true, fail: "web stop", reason: "web stop refused", want: []string{"web stop", "stop", "update --channel dev", "start"}},
		{name: "page start fails", running: true, web: true, fail: "web start --listen [::1]:44581", reason: "web start --listen [::1]:44581 refused", want: []string{"web stop", "stop", "update --channel dev", "start", "web start --listen [::1]:44581"}},
		{name: "room restart fails with page server", running: true, web: true, fail: "start", reason: "start refused", want: []string{"web stop", "stop", "update --channel dev", "start"}},
		{name: "cancelled after stop", running: true, cancelAfterStop: true, want: []string{"stop", "start"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var calls []string
			refusal := errors.New("child failed")
			result, running := runTUIUpdate(ctx, test.running, func(context.Context) (bool, error) {
				return test.running, nil
			}, func(ctx context.Context, args []string) tuiCommandResult {
				if ctx.Err() != nil {
					t.Fatalf("attempted %v with a cancelled context", args)
				}
				call := strings.Join(args, " ")
				calls = append(calls, call)
				if call == "web status --json" {
					if test.web {
						return tuiCommandResult{output: `{"state":"running","listen":"[::1]:44581"}`}
					}
					return tuiCommandResult{output: `{"state":"stopped"}`}
				}
				if call == "stop" && test.cancelAfterStop {
					cancel()
				}
				if call == test.fail || call == "start" && test.fail == "update --channel dev" {
					return tuiCommandResult{stderr: "earlier detail\nteamup: " + call + " refused\n", err: refusal}
				}
				return tuiCommandResult{output: "output: " + call}
			}, []string{"update", "--channel", "dev"})
			want := append([]string{"web status --json"}, test.want...)
			if running != test.running || !slices.Equal(calls, want) || result.notice != test.notice || result.reason != test.reason || errors.Is(result.err, refusal) != (test.fail != "") {
				t.Fatalf("calls %q, result %+v, want calls %q, reason %q and notice %q", calls, result, want, test.reason, test.notice)
			}
		})
	}
}
