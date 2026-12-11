package main

import (
	"context"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
	tea "github.com/charmbracelet/bubbletea"
)

func TestMenuRendersCommandJSON(t *testing.T) {
	m := menuFixture(t)
	if _, err := project.Init(context.Background(), m.cwd); err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Create(m.cwd, toolchain.Document{
		FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform, Channel: "dev",
		Core: toolchain.Core{Source: "local", SourceRef: t.TempDir(), Version: "1.0.0", Commit: "abc", BuildTime: "now", ExecutableSHA256: strings.Repeat("a", 64)},
	}); err != nil {
		t.Fatal(err)
	}
	m.executable = testCommand(t, commandFixture{
		Exit:    1,
		History: `{"items":[{"state":"pending","kind":"create"}]}`,
		Hosts:   `{"hosts":[{"host_id":"host","report":{"adapters":[{"adapter":"codex-app-server","models":[{"model":"fixture-model","efforts":["low"]}],"default_model":"fixture-model"}]}}]}`,
		Cases: []commandFixtureCase{
			{Contains: "plugin status --json", Output: `{"plugins":[{"plugin_id":"teamup.webui","enabled":true}]}`},
			{Contains: "web status --json", Output: `{"state":"running","address":"http://web.example.test:8123","pairing":{"state":"code","code":"JS0N-TEST","until":"2100-01-01T00:00:00Z"}}`},
			{Contains: "status --json", Output: `{"state":"running","updates":[{"part":"teamup.webui","installed":"1.0.0","newest":"2.0.0"},{"part":"core","installed":"1.0.0","newest":"2.0.0"}]}`},
			{Contains: "config show --json", Output: `{"configuration":{"revision":"0123456789ab","entries":[{"key":"display_name","label":"Room name","saved":"JSON room","default":"","group":"room","unit":"text","meaning":"The room name."}]}}`},
			{Contains: "agent list --json", Output: `{"members":[{"id":"member","kind":"agent","display_name":"JSON Agent","control_mode":"managed","membership":"active","presence":"online","worker":{"state":"running","host_id":"host","adapter":"codex-app-server","model":"fixture-model","effort":"low"}},{"id":"pending","kind":"agent","display_name":"Pending Helper","control_mode":"managed","membership":"active","presence":"offline"}]}`},
			{Contains: "agent history pending --limit 1 --json"},
			{Contains: "agent hosts --json"},
			{Contains: "plugin list --json", Output: `{"plugins":[{"plugin_id":"teamup.webui","observed_version":"1.0.0","source_kind":"release"}]}`},
			{Contains: "version --json", Output: `{"manager":{"version":"v1.0.0"}}`},
		},
	})
	command := m.requestRefresh()
	m.Update(command())
	menuContains(t, m.View(), "JSON room", "● Running", "JS0N-TEST", "http://web.example.test:8123", "1 online · 0 need you")
	for _, test := range []struct {
		tab     tuiTab
		phrases []string
	}{
		{agentsTab, []string{"JSON Agent", "Idle", "fixture-model", "Pending Helper", "Creating…"}},
		{settingsTab, []string{"Room name", "JSON room"}},
		{pluginsTab, []string{"Web UI", "On", "1.0.0", "update to 2.0.0"}},
		{helpTab, []string{"v1.0.0 (dev)", "1.0.0 → 2.0.0"}},
	} {
		m.tab = test.tab
		menuContains(t, m.View(), test.phrases...)
	}
}

func TestMenuRefreshSkipsAgentReadsForStoppedRoom(t *testing.T) {
	m := menuFixture(t)
	m.data.room.State = "not_running"
	readTUIAgents(m.executable, m.cwd, &m.data)
	if m.data.agentsErr != nil || len(m.data.agents) != 0 {
		t.Fatalf("stopped snapshot attempted an agent read: %+v", m.data)
	}
}

func TestMenuStoppedPluginsKeepInstalledSelections(t *testing.T) {
	m := menuFixture(t)
	m.tab = pluginsTab
	menuStopped(m)
	m.data.room.Updates = []updateNotice{{Part: "teamup.webui", Newest: "2.0.0"}}
	m.executable = testCommand(t, commandFixture{
		Exit: 1,
		Cases: []commandFixtureCase{
			{Contains: "plugin list --json", Output: `{"plugins":[{"plugin_id":"teamup.webui","observed_version":"1.0.0","source_kind":"release"},{"plugin_id":"teamup.session-manager","observed_version":"3.0.0","source_kind":"dir"}]}`},
		},
	})
	readTUIPlugins(m.executable, m.cwd, &m.data)
	if m.data.pluginsErr != nil {
		t.Fatal(m.data.pluginsErr)
	}
	menuContains(t, m.View(), "—  1.0.0", "update to 2.0.0", "—  3.0.0", "Built from source", "Start the room first.")
	if cmd := menuEnter(t, m, "teamup.webui"); cmd != nil || m.cancel != nil || m.result != "Start the room first." {
		t.Fatalf("stopped plugin could toggle: %q", m.result)
	}
	menuSpecial(m, tea.KeyDown)
	menuContains(t, m.View(), "▸ update to 2.0.0", "Install the available plugin update.")
}

func TestMenuKeepsPluginRegistrationsWhenRoomStopsDuringRefresh(t *testing.T) {
	m := menuFixture(t)
	if _, err := project.Init(context.Background(), m.cwd); err != nil {
		t.Fatal(err)
	}
	m.executable = testCommand(t, commandFixture{
		Exit:  1,
		Hosts: `{"hosts":[]}`,
		Cases: []commandFixtureCase{
			{Contains: "plugin status --json", Exit: 4},
			{Contains: "web status --json", Output: `{"state":"not_running"}`},
			{Contains: "status --json", Output: `{"state":"running"}`},
			{Contains: "agent list --json", Output: `{"members":[{"id":"own-agent","kind":"agent","display_name":"Own agent","membership":"active"}]}`},
			{Contains: "agent hosts --json"},
			{Contains: "plugin list --json", Output: `{"plugins":[{"plugin_id":"teamup.webui","observed_version":"1.2.3"}]}`},
		},
	})
	m.Update(readTUISnapshot(m.executable, m.cwd))
	m.tab = pluginsTab
	if m.data.room.State != "not_running" || m.data.agentsErr != nil || len(m.data.agents) != 1 || m.data.pluginsErr != nil {
		t.Fatalf("idle stop lost the snapshot: %+v", m.data)
	}
	menuContains(t, m.View(), "○ Stopped", "Web UI", "—  1.2.3", "Start the room first.")
}
