package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/plugins"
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

func TestMenuFirstListsPublishBeforeSecondaryReads(t *testing.T) {
	t.Chdir(t.TempDir())
	m := newTUIModel(testCommand(t, commandFixture{
		Exit: 1, Hosts: `{"hosts":[{"host_id":"host"}]}`,
		History: `{"items":[{"state":"pending","kind":"create"}]}`,
		Cases: []commandFixtureCase{
			{Contains: "plugin list --json", Output: `{"plugins":[{"plugin_id":"teamup.webui","observed_version":"1.2.3"}]}`},
			{Contains: "plugin status --json", Output: `{"plugins":[{"plugin_id":"teamup.webui","enabled":true}]}`},
			{Contains: "agent list --json", Output: `{"members":[{"id":"worker","kind":"agent","display_name":"Managed Worker","control_mode":"managed","worker":{"state":"running","host_id":"host","model":"worker-model"}},{"id":"own","kind":"agent","display_name":"Own Agent","presence":"online"},{"id":"new","kind":"agent","display_name":"New Agent","control_mode":"managed"}]}`},
			{Contains: "agent hosts --json"},
			{Contains: "agent history new --limit 1 --json"},
			{Contains: "status --json", Output: `{"state":"running"}`},
		}}))
	initial := m.Init()().(tea.BatchMsg)
	if len(initial) != 6 {
		t.Fatal("plugin list was not started independently of room status")
	}
	m.tab = pluginsTab
	if _, cmd := m.Update(initial[4]()); cmd != nil {
		t.Fatal("plugin status started before the room status result")
	}
	checkPluginPending := func() {
		t.Helper()
		row := menuRow(t, m, "teamup.webui")
		if row.name != "Web UI" || row.value != "…  1.2.3" || menuEnter(t, m, row.id) != nil {
			t.Fatalf("plugin list result while status is pending: %+v", row)
		}
	}
	checkPluginPending()

	_, cmd := m.Update(initial[0]())
	reads := cmd().(tea.BatchMsg)
	// Deliver only the agent list. Hold back hosts and plugin status.
	_, history := m.Update(reads[0]())
	m.tab = agentsTab
	for _, want := range []struct{ id, name, value, suffix string }{
		{"worker", "Managed Worker", "…", "  worker-model"},
		{"own", "Own Agent", "Online", ""},
		{"new", "New Agent", "…", ""},
	} {
		row := menuRow(t, m, want.id)
		if row.name != want.name || row.value != want.value || row.suffix != want.suffix {
			t.Errorf("agent list result while hosts are pending: %+v", row)
		}
	}
	if cmd := menuEnter(t, m, "add"); cmd != nil || m.creation != nil {
		t.Fatal("Add an agent was available while hosts were pending")
	}
	if cmd := menuEnter(t, m, "worker"); cmd != nil || m.agentID != "" {
		t.Fatal("managed worker controls were offered while hosts were pending")
	}
	m.Update(history())
	if row := menuRow(t, m, "new"); row.value != "Creating…" {
		t.Fatalf("history did not resolve the agent state while hosts were pending: %+v", row)
	}
	if row := menuRow(t, m, "worker"); row.value != "…" {
		t.Fatalf("history changed the worker state before hosts returned: %+v", row)
	}
	m.Update(reads[1]())
	if row := menuRow(t, m, "worker"); row.value != "Idle" {
		t.Fatalf("hosts did not resolve the worker state: %+v", row)
	}

	m.tab = pluginsTab
	checkPluginPending()
	m.Update(reads[2]())
	if row := menuRow(t, m, "teamup.webui"); row.value != "On  1.2.3" {
		t.Fatalf("status did not resolve the plugin state: %+v", row)
	}
	cmd = menuEnter(t, m, "teamup.webui")
	if cmd == nil || strings.Join(m.command.args, " ") != "plugin disable teamup.webui" {
		t.Fatal("plugin status did not enable the toggle")
	}
	t.Cleanup(m.cancel)
}

func TestMenuSecondaryReadFailureReplacesAffectedTab(t *testing.T) {
	failure := errors.New("fixture read failed")
	for _, tc := range []struct {
		what string
		tab  tuiTab
		msg  tea.Msg
	}{
		{"agent hosts", agentsTab, tuiFirstRead{section: tuiReadHosts, snapshot: tuiSnapshot{hostsErr: failure}}},
		{"agent history", agentsTab, tuiFirstHistory{id: "managed", err: failure}},
		{"plugin status", pluginsTab, tuiFirstRead{section: tuiReadPluginStatus, snapshot: tuiSnapshot{pluginStatusErr: failure}}},
	} {
		t.Run(tc.what, func(t *testing.T) {
			m := menuFixture(t)
			m.data.agents = []tuiAgent{{ID: "managed", Name: "Managed agent", ControlMode: "managed", historyPending: true}}
			m.data.room.Updates = []updateNotice{{Part: "teamup.webui", Newest: "2.0.0"}}
			registrations := []plugins.PluginStatus{{PluginID: "teamup.webui"}}
			m.data.plugins = registrations
			if read, ok := tc.msg.(tuiFirstRead); ok && read.section == tuiReadPluginStatus {
				read.snapshot.plugins = registrations
				tc.msg = read
			}
			m.firstHistories = 1
			m.tab = tc.tab
			if tc.what == "agent history" {
				m.confirm("Remove agent?", func() tea.Cmd {
					t.Fatal("a dialog from the failed tab still accepted Enter")
					return nil
				})
			}
			m.Update(tc.msg)
			rows := m.rows()
			if len(rows) != 1 || rows[0].value != "Couldn't read "+tc.what+": fixture read failed" {
				t.Fatalf("failure did not replace the tab: %+v", rows)
			}
			if rows[0].enter != nil || rows[0].alternate != nil || m.dialog != nil || menuEnter(t, m, rows[0].id) != nil {
				t.Fatal("failed tab still offered an action")
			}
			m.tab = roomTab
			if row := menuRow(t, m, "web"); row.enter == nil {
				t.Fatal("failed secondary read disabled the Room tab")
			}
		})
	}
}

func TestMenuLateAgentListDoesNotStartHistoryAfterRoomStops(t *testing.T) {
	m := menuFixture(t)
	m.firstReads, m.refreshing, m.tab = tuiReadAgents|tuiReadHosts, true, agentsTab
	m.Update(tuiFirstRead{section: tuiReadHosts, snapshot: tuiSnapshot{room: tuiRoomStatus{State: "not_running"}}})
	if rows := m.rows(); len(rows) != 1 || rows[0].id != "start-room" {
		t.Fatalf("confirmed stop did not take effect while the list was pending: %+v", rows)
	}
	_, cmd := m.Update(tuiFirstRead{section: tuiReadAgents, snapshot: tuiSnapshot{
		room:   tuiRoomStatus{State: "running"},
		agents: []tuiAgent{{ID: "managed", Name: "Managed agent", ControlMode: "managed"}},
	}})
	if cmd != nil || m.refreshing {
		t.Fatal("late list scheduled history after the room stopped")
	}
	if rows := m.rows(); len(rows) != 1 || rows[0].id != "start-room" {
		t.Fatalf("late list replaced the stopped view: %+v", rows)
	}
}

func TestMenuReadFailureClosesActionDialog(t *testing.T) {
	failure := errors.New("fixture read failed")
	for _, tc := range []struct {
		tab     tuiTab
		row     string
		what    string
		section tuiReadSection
		fail    func(*tuiSnapshot)
	}{
		{roomTab, "display_name", "web page server status", tuiReadWeb, func(s *tuiSnapshot) { s.webErr = failure }},
		{helpTab, "update", "version", tuiReadVersion, func(s *tuiSnapshot) { s.versionErr = failure }},
		{settingsTab, "display_name", "settings", tuiReadConfig, func(s *tuiSnapshot) { s.configErr = failure }},
	} {
		t.Run(tabNames[tc.tab], func(t *testing.T) {
			for _, read := range []string{"first read", "refresh"} {
				t.Run(read, func(t *testing.T) {
					m := menuFixture(t)
					m.tab = tc.tab
					m.data.room.Updates = []updateNotice{{Part: "core", Installed: "1.0.0", Newest: "2.0.0"}}
					m.data.config = httpapi.ConfigDocument{
						Revision: "config-revision",
						Entries:  []httpapi.ConfigEntry{{Key: "display_name", Label: "Room name", Group: "room", Unit: "text", Saved: "Original"}},
					}
					menuEnter(t, m, tc.row)
					if m.dialog == nil {
						t.Fatal("fixture did not open the action dialog")
					}
					if tc.tab == helpTab {
						menuSpecial(m, tea.KeyRight)
					} else {
						m.input.SetValue("Changed")
					}
					next := m.data
					tc.fail(&next)
					if read == "first read" {
						m.firstReads = tc.section
						m.Update(tuiFirstRead{section: tc.section, snapshot: next})
					} else {
						m.Update(next)
					}
					if m.dialog != nil || menuSpecial(m, tea.KeyEnter) != nil || m.cancel != nil {
						t.Fatal("the read failure left the action dialog available")
					}
					menuContains(t, m.View(), "Couldn't read "+tc.what+": fixture read failed")
					if tc.tab != helpTab {
						m.tab = helpTab
						if row := menuRow(t, m, "update"); row.enter == nil {
							t.Fatal("the failure disabled an unrelated tab")
						}
					}
				})
			}
		})
	}
}

func TestMenuRefreshSkipsHistoryWhenHostsDetectsStop(t *testing.T) {
	m := menuFixture(t)
	if _, err := project.Init(context.Background(), m.cwd); err != nil {
		t.Fatal(err)
	}
	lastOutput := filepath.Join(t.TempDir(), "last-output")
	t.Setenv("STATUS_OUT", lastOutput)
	m.executable = testCommand(t, commandFixture{
		Exit: 1, Hosts: "hosts failed", History: `{"items":[]}`, WriteStatus: true,
		Cases: []commandFixtureCase{
			{Contains: "agent list --json", Output: `{"members":[{"id":"managed","kind":"agent","display_name":"Managed agent","control_mode":"managed"}]}`},
			{Contains: "agent hosts --json", Exit: 4},
			{Contains: "agent history managed --limit 1 --json"},
		},
	})
	readTUIAgentsAndCheckRoom(m.executable, m.cwd, &m.data)
	last, err := os.ReadFile(lastOutput)
	if err != nil {
		t.Fatal(err)
	}
	if string(last) != "hosts failed" {
		t.Fatalf("refresh read past the hosts failure: last response %q", last)
	}
	m.tab = agentsTab
	if rows := m.rows(); len(rows) != 1 || rows[0].id != "start-room" {
		t.Fatalf("refresh did not show the stopped view: %+v", rows)
	}
}
