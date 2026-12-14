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
		FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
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
			{Contains: "web status --json", Output: `{"state":"running","listen":"0.0.0.0:8123","address":"http://web.example.test:8123","pairing":{"state":"code","code":"JS0N-TEST","until":"2100-01-01T00:00:00Z"}}`},
			{Contains: "status --json", Output: `{"state":"running","updates":[{"part":"teamup.webui","installed":"1.0.0","newest":"2.0.0"},{"part":"teamup","installed":"1.0.0","newest":"2.0.0"}]}`},
			{Contains: "config show --json", Output: `{"configuration":{"revision":"0123456789ab","entries":[{"key":"display_name","label":"Room name","saved":"JSON room","default":"","group":"room","unit":"text","meaning":"The room name."}]}}`},
			{Contains: "agent list --json", Output: `{"members":[{"id":"member","kind":"agent","display_name":"JSON Agent","control_mode":"managed","membership":"active","presence":"online","worker":{"state":"running","host_id":"host","adapter":"codex-app-server","model":"fixture-model","effort":"low"}},{"id":"pending","kind":"agent","display_name":"Pending Helper","control_mode":"managed","membership":"active","presence":"offline"}]}`},
			{Contains: "agent history pending --limit 1 --json"},
			{Contains: "agent hosts --json"},
			{Contains: "plugin list --json", Output: `{"plugins":[{"plugin_id":"teamup.webui","component_kind":"client","observed_version":"1.0.0","source_kind":"release"}]}`},
			{Contains: "version --json", Output: `{"manager":{"version":"1.0.0","channel":"dev"}}`},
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
		{pluginsTab, []string{"Web UI", "Running on 0.0.0.0:8123", "1.0.0", "update to 2.0.0"}},
		{helpTab, []string{"1.0.0 (dev) · this room runs 1.0.0", "Update to 2.0.0", "2.0.0 available"}},
	} {
		m.tab = test.tab
		menuContains(t, m.View(), test.phrases...)
	}
}

func TestMenuRefreshSkipsAgentReadsForStoppedRoom(t *testing.T) {
	m := menuFixture(t)
	m.data.room.State = "not_running"
	lastOutput := filepath.Join(t.TempDir(), "last-output")
	t.Setenv("STATUS_OUT", lastOutput)
	m.executable = testCommand(t, commandFixture{WriteStatus: true})
	readTUIAgentsAndCheckRoom(m.executable, m.cwd, &m.data)
	if _, err := os.Stat(lastOutput); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stopped refresh invoked an agent command: %v", err)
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
			{Contains: "plugin list --json", Output: `{"plugins":[{"plugin_id":"teamup.webui","component_kind":"client","observed_version":"1.0.0","source_kind":"release"},{"plugin_id":"teamup.session-manager","observed_version":"3.0.0","source_kind":"dir"}]}`},
		},
	})
	readTUIPlugins(m.executable, m.cwd, &m.data)
	if m.data.pluginsErr != nil {
		t.Fatal(m.data.pluginsErr)
	}
	menuContains(t, m.View(), "Stopped  1.0.0", "update to 2.0.0", "—  3.0.0", "Built from source")
	menuEnter(t, m, plugins.SessionManagerPluginID)
	if cmd := menuEnter(t, m, "enabled"); cmd != nil || m.cancel != nil || m.result != "Start the room first." {
		t.Fatalf("stopped plugin could toggle: %q", m.result)
	}
	if row := menuRow(t, m, "restart"); row.enter != nil || row.disabled != "Start the room first." {
		t.Fatalf("stopped plugin can restart: %+v", row)
	}
	menuSpecial(m, tea.KeyEsc)
	if selected := *m.selection(); selected != plugins.SessionManagerPluginID {
		t.Fatalf("return from plugin selected %q", selected)
	}
	m.selectRow("teamup.webui")
	menuSpecial(m, tea.KeyDown)
	menuContains(t, m.View(), "> update to 2.0.0", "Install the available plugin update.")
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
			{Contains: "plugin list --json", Output: `{"plugins":[{"plugin_id":"teamup.webui","component_kind":"client","observed_version":"1.2.3"}]}`},
		},
	})
	m.Update(readTUISnapshot(m.executable, m.cwd))
	m.tab = pluginsTab
	if m.data.room.State != "not_running" || m.data.agentsErr != nil || len(m.data.agents) != 1 || m.data.pluginsErr != nil {
		t.Fatalf("idle stop lost the snapshot: %+v", m.data)
	}
	menuContains(t, m.View(), "○ Stopped", "Web UI", "Stopped  1.2.3")
}

func TestMenuFirstListsPublishBeforeSecondaryReads(t *testing.T) {
	t.Chdir(t.TempDir())
	m := newTUIModel(testCommand(t, commandFixture{
		Exit: 1, Hosts: `{"hosts":[{"host_id":"host"}]}`,
		History: `{"items":[{"state":"pending","kind":"create"}]}`,
		Cases: []commandFixtureCase{
			{Contains: "plugin list --json", Output: `{"plugins":[{"plugin_id":"teamup.webui","component_kind":"client","observed_version":"1.2.3"}]}`},
			{Contains: "web status --json", Output: `{"state":"running","listen":"127.0.0.1:8123","address":"http://127.0.0.1:8123/"}`},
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
	checkPluginPending()
	m.Update(initial[1]())
	if row := menuRow(t, m, "teamup.webui"); row.value != "Running on 127.0.0.1:8123  1.2.3" {
		t.Fatalf("web status did not resolve the plugin state: %+v", row)
	}
	menuEnter(t, m, "teamup.webui")
	cmd = menuEnter(t, m, "web")
	if cmd == nil || strings.Join(m.command.args, " ") != "web stop" {
		t.Fatal("the Web UI plugin did not offer to stop its server")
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
		kind    string
		what    string
		section tuiReadSection
		fail    func(*tuiSnapshot)
	}{
		{roomTab, "display_name", "edit", "web page server status", tuiReadWeb, func(s *tuiSnapshot) { s.webErr = failure }},
		{roomTab, "idle_timeout_ms", "pick", "room status", tuiReadRoom, func(s *tuiSnapshot) { s.roomErr = failure }},
		{agentsTab, "name", "edit", "agent hosts", tuiReadHosts, func(s *tuiSnapshot) { s.hostsErr = failure }},
		{agentsTab, "remove", "pick", "agents", tuiReadAgents, func(s *tuiSnapshot) { s.agentsErr = failure }},
		{agentsTab, "remove", "confirm", "agent hosts", tuiReadHosts, func(s *tuiSnapshot) { s.hostsErr = failure }},
		{settingsTab, "display_name", "edit", "settings", tuiReadConfig, func(s *tuiSnapshot) { s.configErr = failure }},
		{settingsTab, "idle_timeout_ms", "pick", "settings", tuiReadConfig, func(s *tuiSnapshot) { s.configErr = failure }},
		{pluginsTab, "enabled", "confirm", "plugin status", tuiReadPluginStatus, func(s *tuiSnapshot) { s.pluginStatusErr = failure }},
		{helpTab, "update", "confirm", "version", tuiReadVersion, func(s *tuiSnapshot) { s.versionErr = failure }},
		{helpTab, "channel", "pick", "version", tuiReadVersion, func(s *tuiSnapshot) { s.versionErr = failure }},
		{roomTab, "display_name", "details", "web page server status", tuiReadWeb, func(s *tuiSnapshot) { s.webErr = failure }},
		{agentsTab, "remove", "details", "agent hosts", tuiReadHosts, func(s *tuiSnapshot) { s.hostsErr = failure }},
		{settingsTab, "display_name", "details", "settings", tuiReadConfig, func(s *tuiSnapshot) { s.configErr = failure }},
		{pluginsTab, "enabled", "details", "plugin status", tuiReadPluginStatus, func(s *tuiSnapshot) { s.pluginStatusErr = failure }},
		{helpTab, "update", "details", "version", tuiReadVersion, func(s *tuiSnapshot) { s.versionErr = failure }},
	} {
		t.Run(tabNames[tc.tab]+"/"+tc.kind, func(t *testing.T) {
			for _, read := range []string{"first read failure", "refresh failure", "stopped", "running again"} {
				t.Run(read, func(t *testing.T) {
					m := menuFixture(t)
					m.tab = tc.tab
					m.data.room.Updates = []updateNotice{{Part: "teamup", Installed: "1.0.0", Newest: "2.0.0"}}
					never := int64(0)
					m.data.config = httpapi.ConfigDocument{
						Revision: "config-revision",
						Entries: []httpapi.ConfigEntry{
							{Key: "display_name", Label: "Room name", Group: "room", Unit: "text", Saved: "Original"},
							{Key: "idle_timeout_ms", Label: "Stop the room after", Group: "room", Unit: "duration_ms", Saved: 600000, NeverValue: &never},
						},
					}
					switch tc.tab {
					case agentsTab:
						if tc.kind == "edit" {
							m.creation = &tuiCreation{step: tuiCreateName, name: "Original"}
						} else {
							m.agentID = "own"
							m.data.agents = []tuiAgent{{ID: "own", Name: "Own agent"}}
						}
					case pluginsTab:
						m.pluginID = plugins.SessionManagerPluginID
						m.data.plugins = []plugins.PluginStatus{{PluginID: plugins.SessionManagerPluginID, Enabled: true}}
					}
					if tc.kind == "details" {
						m.selectRow(tc.row)
						m.result, m.details = "Earlier command failed", "earlier failure details"
						menuKey(m, 'd')
					} else {
						menuEnter(t, m, tc.row)
					}
					if tc.tab == agentsTab && tc.kind == "confirm" {
						menuSpecial(m, tea.KeyEnter)
					}
					if m.dialog == nil || m.dialog.kind != tc.kind {
						t.Fatalf("fixture did not open the %s dialog: %+v", tc.kind, m.dialog)
					}
					switch tc.kind {
					case "confirm":
						menuSpecial(m, tea.KeyRight)
					case "edit":
						m.input.SetValue("Changed")
					case "pick":
						menuSpecial(m, tea.KeyDown)
					}
					next := m.data
					switch read {
					case "stopped", "running again":
						next.room.State = "not_running"
						if read == "running again" {
							m.data.room.State = "not_running"
							next.room.State = "running"
						}
						m.Update(next)
						wantClosed := tc.tab == agentsTab || tc.tab == pluginsTab || tc.tab == helpTab && tc.kind == "confirm"
						if gotClosed := m.dialog == nil; gotClosed != wantClosed {
							t.Fatalf("dialog closed = %t, want %t", gotClosed, wantClosed)
						}
						return
					case "first read failure":
						tc.fail(&next)
						m.firstReads = tc.section
						m.Update(tuiFirstRead{section: tc.section, snapshot: next})
					case "refresh failure":
						tc.fail(&next)
						m.Update(next)
					}
					stillOpen := m.dialog != nil
					if cmd := menuSpecial(m, tea.KeyEnter); stillOpen || cmd != nil || m.cancel != nil {
						if m.cancel != nil {
							m.cancel()
						}
						t.Fatal("the read failure left the action dialog available")
					}
					menuContains(t, m.View(), "Couldn't read "+tc.what+": fixture read failed")
					if tc.tab != helpTab && tc.section != tuiReadRoom {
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

func TestMenuRefreshSkipsDependentReadsAfterConfirmedStop(t *testing.T) {
	for _, tc := range []struct {
		name, listOutput, wantLast string
		listExit                   int
	}{
		{"list detects stop", "list failed", "list failed", 4},
		{"hosts detect stop", `{"members":[{"id":"managed","kind":"agent","display_name":"Managed agent","control_mode":"managed"}]}`, "hosts failed", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := menuFixture(t)
			if _, err := project.Init(context.Background(), m.cwd); err != nil {
				t.Fatal(err)
			}
			lastOutput := filepath.Join(t.TempDir(), "last-output")
			t.Setenv("STATUS_OUT", lastOutput)
			m.executable = testCommand(t, commandFixture{
				Exit: 1, Hosts: "hosts failed", History: `{"items":[]}`, WriteStatus: true,
				Cases: []commandFixtureCase{
					{Contains: "agent list --json", Output: tc.listOutput, Exit: tc.listExit},
					{Contains: "agent hosts --json", Exit: 4},
					{Contains: "agent history managed --limit 1 --json"},
				},
			})
			readTUIAgentsAndCheckRoom(m.executable, m.cwd, &m.data)
			last, err := os.ReadFile(lastOutput)
			if err != nil {
				t.Fatal(err)
			}
			if string(last) != tc.wantLast {
				t.Fatalf("refresh read past the confirmed stop: last response %q, want %q", last, tc.wantLast)
			}
			m.tab = agentsTab
			if rows := m.rows(); len(rows) != 1 || rows[0].id != "start-room" {
				t.Fatalf("refresh did not show the stopped view: %+v", rows)
			}
		})
	}
}

func TestMenuFirstStoppedStatusDoesNotDispatchAgentReads(t *testing.T) {
	m := menuFixture(t)
	m.tab = agentsTab
	m.firstReads, m.refreshing = tuiReadRoom|tuiReadAgents|tuiReadHosts, true
	_, cmd := m.Update(tuiFirstRead{section: tuiReadRoom, snapshot: tuiSnapshot{room: tuiRoomStatus{State: "not_running"}}})
	if cmd != nil || m.refreshing {
		t.Fatal("first stopped status dispatched agent reads")
	}
	if rows := m.rows(); len(rows) != 1 || rows[0].id != "start-room" {
		t.Fatalf("stopped room did not show the stopped view: %+v", rows)
	}
}

func TestMenuUnrelatedReadFailureKeepsOpenDialog(t *testing.T) {
	m := menuFixture(t)
	m.tab = helpTab
	m.data.room.Updates = []updateNotice{{Part: "teamup", Installed: "1.0.0", Newest: "2.0.0"}}
	menuEnter(t, m, "update")
	before := m.dialog
	if before == nil || before.kind != "confirm" {
		t.Fatal("fixture did not open the update confirmation")
	}
	m.Update(tuiFirstRead{section: tuiReadWeb, snapshot: tuiSnapshot{webErr: errors.New("web read failed")}})
	if m.dialog != before {
		t.Fatal("a Room read failure dismissed a Help dialog")
	}
	menuSpecial(m, tea.KeyRight)
	if cmd := menuSpecial(m, tea.KeyEnter); cmd == nil || m.cancel == nil {
		t.Fatal("the unrelated confirmation stopped accepting Enter")
	}
	t.Cleanup(m.cancel)
}

func TestMenuHostsStopClosesEarlyAgentRemoval(t *testing.T) {
	m := menuFixture(t)
	m.tab = agentsTab
	m.firstReads, m.refreshing = tuiReadAgents|tuiReadHosts, true
	m.Update(tuiFirstRead{section: tuiReadAgents, snapshot: tuiSnapshot{
		room:   tuiRoomStatus{State: "running"},
		agents: []tuiAgent{{ID: "own", Name: "Own agent"}},
	}})
	menuEnter(t, m, "own")
	menuEnter(t, m, "remove")
	menuSpecial(m, tea.KeyEnter)
	if m.dialog == nil || m.dialog.kind != "confirm" {
		t.Fatal("fixture did not open the removal confirmation")
	}
	menuSpecial(m, tea.KeyRight)
	m.Update(tuiFirstRead{section: tuiReadHosts, snapshot: tuiSnapshot{room: tuiRoomStatus{State: "not_running"}}})
	if m.dialog != nil {
		cmd := menuSpecial(m, tea.KeyEnter)
		if m.cancel != nil {
			m.cancel()
		}
		t.Fatalf("confirmed stop left the removal dialog open, dispatched command: %t", cmd != nil)
	}
	if rows := m.rows(); len(rows) != 1 || rows[0].id != "start-room" {
		t.Fatalf("confirmed stop did not show the stopped view: %+v", rows)
	}
}

func TestMenuRefreshClosesDialogWhenItsRowDisappears(t *testing.T) {
	m := menuFixture(t)
	m.tab = helpTab
	m.data.room.Updates = []updateNotice{{Part: "teamup", Installed: "1.0.0", Newest: "2.0.0"}}
	menuEnter(t, m, "update")
	if m.dialog == nil {
		t.Fatal("fixture did not open the update confirmation")
	}
	next := m.data
	next.room.Updates = nil
	m.Update(next)
	if m.dialog != nil {
		t.Fatal("the refresh kept the confirmation for an unavailable update")
	}
}
