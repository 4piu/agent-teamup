package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/httpapi"
	tea "github.com/charmbracelet/bubbletea"
)

func menuConfigFixture(t *testing.T) httpapi.ConfigDocument {
	t.Helper()
	var fixture httpapi.ConfigDocument
	raw := `{"revision":"0123456789ab","entries":[
		{"key":"display_name","label":"Room name","saved":"Sample room","default":"","unit":"text","group":"room","meaning":"The name shown at the top of the page."},
		{"key":"on_demand","label":"Auto start and stop","saved":false,"default":true,"unit":"boolean","start_only":true,"group":"room","meaning":"Control automatic starts."},
		{"key":"idle_timeout_ms","label":"Stop the room after","saved":600000,"default":600000,"unit":"duration_ms","minimum":10000,"maximum":86400000,"shown_with":"on_demand","group":"room"},
		{"key":"max_message_bytes","label":"Max message size","saved":25165824,"default":512,"unit":"bytes","minimum":1,"maximum":268435456,"group":"messages"},
		{"key":"land_message_count","label":"Messages per delivery","saved":3,"default":3,"unit":"count","minimum":1,"maximum":10,"group":"messages"},
		{"key":"low_delay_ms","label":"Low priority wait","saved":-1,"default":120000,"unit":"duration_ms","minimum":1000,"maximum":3600000,"never_value":-1,"group":"delivery"},
		{"key":"limit_resume","label":"After a usage limit resets","saved":"mail","default":"always","unit":"choice","group":"delivery"},
		{"key":"format_version","label":"File format","saved":2,"unit":"format","group":"advanced"}
	]}`
	if err := json.Unmarshal([]byte(raw), &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func TestMenuSettingsGroupsAndUnits(t *testing.T) {
	m := menuFixture(t)
	m.tab = settingsTab
	m.data.config = menuConfigFixture(t)
	menuContains(t, m.View(), "▾ Room", "▸ Messages", "▸ Delivery", "▸ Attachments", "▸ Usage", "▸ Logs and backups", "▸ Advanced")
	for _, row := range m.rows() {
		if row.id == "idle_timeout_ms" || row.id == "max_message_bytes" || row.id == "format_version" {
			t.Fatalf("hidden row %s", row.id)
		}
	}
	m.data.config.Entries[1].Saved = true
	if row := menuRow(t, m, "idle_timeout_ms"); row.value != "10 minutes" || row.allowed != "10 seconds to 1 day" || row.defaultValue != "10 minutes" {
		t.Fatalf("duration row: %#v", row)
	}
	menuEnter(t, m, "messages")
	if row := menuRow(t, m, "max_message_bytes"); row.value != "24 MB" || row.defaultValue != "512 bytes" {
		t.Fatalf("size row: %#v", row)
	}
	m.selectRow("max_message_bytes")
	menuContains(t, m.View(), "Default: 512 bytes", "1 byte to 256 MB")
	menuEnter(t, m, "max_message_bytes")
	menuContains(t, m.View(), "24 MB", "Enter save · Esc cancel")
	m.input.SetValue("2 kb")
	menuSpecial(m, tea.KeyEnter)
	if !slices.Equal(m.command.args, []string{"config", "set", "max_message_bytes", "2048"}) {
		t.Fatalf("size command: %q", m.command.args)
	}
	m.executable = menuConfigCommand(t, m.data.config)
	_, refresh := m.Update(tuiCommandResult{})
	m.Update(refresh())
	menuContains(t, m.View(), "Saved.")

	menuEnter(t, m, "delivery")
	menuEnter(t, m, "low_delay_ms")
	menuContains(t, m.View(), "After a wait", "Never")
	menuSpecial(m, tea.KeyUp)
	menuSpecial(m, tea.KeyEnter)
	if m.input.Value() != "2 minutes" {
		t.Fatalf("restored wait %q", m.input.Value())
	}
	menuSpecial(m, tea.KeyEscape)
	menuEnter(t, m, "limit_resume")
	menuContains(t, m.View(), "Carry on with its work", "Only if messages are waiting", "Wait until I start it")
	menuSpecial(m, tea.KeyDown)
	menuSpecial(m, tea.KeyEnter)
	if !slices.Equal(m.command.args, []string{"config", "set", "limit_resume", "never"}) {
		t.Fatalf("choice command: %q", m.command.args)
	}
	m.cancel()
}

func TestMenuNumberFormatsAndParsing(t *testing.T) {
	for _, test := range []struct {
		unit, text, want string
		factor, value    int64
	}{
		{"duration_ms", "1500 milliseconds", "1500 milliseconds", 1000, 1500},
		{"duration_ms", "1 MINUTE", "1 minute", 1000, 60000},
		{"duration_ms", "10", "10 minutes", 60000, 600000},
		{"bytes", "24 mb", "24 MB", 1, 25165824},
		{"bytes", "1 byte", "1 byte", 1024, 1},
		{"per_second", "12 per second", "12 per second", 1, 12},
		{"percent", "83", "83%", 1, 83},
		{"count", "5", "5", 1, 5},
	} {
		value, err := tuiParseNumber(test.text, test.unit, test.factor)
		if err != nil || value != test.value || tuiFormatNumber(value, test.unit, nil) != test.want {
			t.Errorf("%q -> %d (%v) -> %q, want %d -> %q", test.text, value, err, tuiFormatNumber(value, test.unit, nil), test.value, test.want)
		}
	}
	for _, input := range []string{"", "2 hours ago", "9999999999999999 days", "1.5 minutes", "20 bytes"} {
		if _, err := tuiParseNumber(input, "duration_ms", 1); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestMenuSavesTheRevisionThatWasShownAtEditStart(t *testing.T) {
	m := menuFixture(t)
	m.data.config = menuConfigFixture(t)
	m.data.config.Revision = "0123456789ab"
	menuEnter(t, m, "display_name")
	m.input.SetValue("New name")
	snapshot := m.data
	snapshot.config.Revision = "123456789abc"
	m.Update(snapshot)
	menuSpecial(m, tea.KeyEnter)
	if !slices.Equal(m.command.args, []string{"config", "set", "display_name", "New name"}) ||
		!slices.Equal(m.command.env, []string{cli.ConfigMenuRevision + "=0123456789ab"}) {
		t.Fatalf("save should use the revision seen before the refresh: %#v", m.command)
	}
	m.cancel()
}

func menuConfigCommand(t *testing.T, document httpapi.ConfigDocument) string {
	t.Helper()
	config, err := json.Marshal(struct{ Configuration httpapi.ConfigDocument }{document})
	if err != nil {
		t.Fatal(err)
	}
	return testCommand(t, commandFixture{
		Exit: 1,
		Cases: []commandFixtureCase{
			{Contains: "config show --json", Output: string(config)},
			{Contains: "status --json", Output: `{"state":"not_running"}`},
		},
	})
}

func TestMenuAcknowledgesSettingsSaveAfterFreshRevision(t *testing.T) {
	m := menuFixture(t)
	m.tab = settingsTab
	shown := menuConfigFixture(t)
	shown.Revision = "0123456789ab"
	m.data.config = shown
	m.executable = menuConfigCommand(t, shown)
	oldSnapshot := m.requestRefresh()()
	menuEnter(t, m, "display_name")
	m.input.SetValue("Menu journey")
	menuSpecial(m, tea.KeyEnter)
	t.Cleanup(m.cancel)

	saved := menuConfigFixture(t)
	saved.Revision = "123456789abc"
	saved.Entries[0].Saved = "Menu journey"
	m.executable = menuConfigCommand(t, saved)
	m.Update(tuiCommandResult{})
	if strings.Contains(m.View(), "Saved.") || m.cancel == nil {
		t.Fatal("save was acknowledged while a pre-save read was in flight")
	}
	_, readAfterSave := m.Update(oldSnapshot)
	if readAfterSave == nil || m.data.config.Revision != shown.Revision || strings.Contains(m.View(), "Saved.") {
		t.Fatal("pre-save read acknowledged the save")
	}
	if cmd := menuEnter(t, m, "on_demand"); cmd != nil || m.dialog != nil {
		t.Fatal("a second edit was admitted before the new revision arrived")
	}
	m.Update(readAfterSave())
	if !strings.Contains(m.View(), "Saved.") || m.data.config.Revision != saved.Revision || m.cancel != nil {
		t.Fatalf("save didn't acknowledge the fresh configuration: revision %q, result %q", m.data.config.Revision, m.result)
	}
	menuContains(t, m.View(), "Menu journey")
	menuEnter(t, m, "on_demand")
	if !slices.Equal(m.command.env, []string{cli.ConfigMenuRevision + "=" + saved.Revision}) {
		t.Fatalf("second save sent the wrong revision: %q", m.command.env)
	}
	t.Cleanup(m.cancel)
}

func TestMenuReportsCommittedSaveWhenRefreshingSettingsFails(t *testing.T) {
	for _, test := range []struct {
		name string
		read commandFixtureCase
	}{
		{"read error", commandFixtureCase{Contains: "config show --json", Output: "settings unavailable\n", Exit: 1}},
		{"missing revision", commandFixtureCase{Contains: "config show --json", Output: `{"configuration":{}}`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := menuFixture(t)
			m.tab = settingsTab
			m.data.config = menuConfigFixture(t)
			m.executable = testCommand(t, commandFixture{Exit: 1, Cases: []commandFixtureCase{
				{Contains: "config set on_demand true"},
				test.read,
			}})
			result := runMenuCommand(t, menuEnter(t, m, "on_demand"))
			if result.err != nil {
				t.Fatalf("fixture write failed: %v", result.err)
			}
			_, refresh := m.Update(result)
			m.Update(refresh())
			if m.cancel != nil || m.awaitingSettingsRefresh || m.data.config.Revision != "" {
				t.Fatal("read failure left a pending save or a usable revision")
			}
			if strings.Contains(m.View(), "Couldn't save") || !strings.HasPrefix(m.result, "Saved. Couldn't read the settings again: ") {
				t.Fatalf("the write and read outcomes were conflated: %q", m.result)
			}
			menuContains(t, m.View(), "Couldn't read settings", "d details")
			detail := m.data.configErr.Error()
			menuKey(m, 'd')
			menuContains(t, m.View(), detail, "Esc back")
			menuSpecial(m, tea.KeyEscape)
			if rows := m.rows(); len(rows) != 1 || rows[0].enter != nil {
				t.Fatal("settings were editable without a current revision")
			}
			refreshed := menuConfigFixture(t)
			refreshed.Revision = "123456789abc"
			m.executable = menuConfigCommand(t, refreshed)
			m.Update(m.requestRefresh()())
			menuEnter(t, m, "on_demand")
			if !slices.Equal(m.command.env, []string{cli.ConfigMenuRevision + "=" + refreshed.Revision}) {
				t.Fatalf("edit after recovery used revision environment %q", m.command.env)
			}
			t.Cleanup(m.cancel)
		})
	}
}

func TestMenuApplyReportsRoomStoppedBeforeReload(t *testing.T) {
	m := menuFixture(t)
	m.tab = settingsTab
	m.data.room.State = "running"
	m.data.config = menuConfigFixture(t)
	edited := true
	m.data.config.FilesEdited = &edited
	const stopped = "The room isn't running. Changes apply when it starts."
	m.executable = testCommand(t, commandFixture{Exit: 1, Cases: []commandFixtureCase{
		{Contains: "config reload", Output: stopped + "\n"},
		{Contains: "config show --json", Output: `{"configuration":{"revision":"abcdef012345"}}`},
		{Contains: "status --json", Output: `{"state":"not_running"}`},
	}})
	result := runMenuCommand(t, menuEnter(t, m, "apply-edited-settings"))
	if result.err != nil {
		t.Fatalf("the stopped-room command should exit successfully: %v", result.err)
	}
	_, refresh := m.Update(result)
	if refresh == nil {
		t.Fatal("the stopped-room result didn't refresh the menu")
	}
	m.Update(refresh())
	menuContains(t, m.View(), "Stopped", stopped)
	if m.data.room.State != "not_running" || strings.Contains(m.View(), "Applied the edited settings.") || strings.Contains(m.View(), "[Apply]") {
		t.Fatalf("Apply didn't return to the stopped view: %s", m.View())
	}
}

func TestMenuReportsAppliedSettingsWhenRefreshingFails(t *testing.T) {
	m := menuFixture(t)
	m.tab = settingsTab
	m.data.config = menuConfigFixture(t)
	edited := true
	m.data.config.FilesEdited = &edited
	m.settingsProblems = []string{"previous refusal"}
	m.executable = testCommand(t, commandFixture{Exit: 1, Cases: []commandFixtureCase{
		{Contains: "config reload", Output: "Applied configuration 123456789abc.\n"},
	}})
	result := runMenuCommand(t, menuEnter(t, m, "apply-edited-settings"))
	if result.err != nil {
		t.Fatalf("fixture reload failed: %v", result.err)
	}
	_, refresh := m.Update(result)
	m.Update(refresh())
	menuContains(t, m.View(), "Applied the edited settings. Couldn't read them again:", "d details")
	if len(m.settingsProblems) != 0 {
		t.Fatal("successful Apply retained the old refusal")
	}
}

func TestMenuCannotSubmitHiddenSettingDialogs(t *testing.T) {
	for _, test := range []struct{ key, dialog string }{
		{"display_name", "edit"},
		{"limit_resume", "pick"},
	} {
		t.Run(test.dialog, func(t *testing.T) {
			m := menuFixture(t)
			m.tab = settingsTab
			m.groups["Delivery"] = true
			m.data.config = menuConfigFixture(t)
			menuEnter(t, m, test.key)
			if m.dialog == nil || m.dialog.kind != test.dialog {
				t.Fatal("didn't open the expected setting dialog")
			}
			m.Update(tea.WindowSizeMsg{Width: 39, Height: 10})
			menuContains(t, m.View(), "Make the terminal larger")
			if cmd := menuSpecial(m, tea.KeyEnter); cmd != nil || m.cancel != nil || m.dialog == nil {
				t.Fatal("Enter submitted or closed a hidden setting dialog")
			}
			menuSpecial(m, tea.KeyEscape)
			if m.dialog != nil {
				t.Fatal("Esc couldn't dismiss the hidden dialog")
			}
		})
	}
}

func TestMenuAppliesHandEditedSettingsAndShowsReloadProblems(t *testing.T) {
	m := menuFixture(t)
	m.tab = settingsTab
	m.data.config = menuConfigFixture(t)
	edited := true
	m.data.config.FilesEdited = &edited
	m.data.config.Entries[0].Running = "Current room"
	m.data.config.Entries[1].Running = false
	m.data.config.Entries[1].Saved = true
	m.executable = testCommand(t, commandFixture{
		Exit: 1,
		Cases: []commandFixtureCase{
			{Contains: "config reload", Output: "Nothing applied.\nsettings.json: excerpt_bytes: invalid value\n", Exit: 1},
		},
	})
	rows := m.rows()
	if len(rows) == 0 || rows[0].name != "Edited by hand" || rows[0].value != "[Apply]" {
		t.Fatalf("missing first Apply row: %+v", rows)
	}
	if rows[0].meaning != "The settings files were edited outside Teamup. Apply loads them into the room." {
		t.Fatalf("Apply help = %q", rows[0].meaning)
	}
	menuContains(t, m.View(), "The settings files were edited outside", "Teamup. Apply loads them into the", "room.")
	if row := menuRow(t, m, "display_name"); row.value != "Current room" || row.disabled != "Apply the edited files first." {
		t.Fatalf("room name isn't a disabled running value: %+v", row)
	}
	if cmd := menuEnter(t, m, "display_name"); cmd != nil || m.cancel != nil || m.result != "Apply the edited files first." {
		t.Fatal("a setting was editable before Apply")
	}
	for _, row := range m.rows() {
		if row.id == "idle_timeout_ms" {
			t.Fatal("room shows timeout when its running auto-start setting is off")
		}
	}

	failure := runMenuCommand(t, menuEnter(t, m, "apply-edited-settings"))
	if !slices.Equal(m.command.args, []string{"config", "reload"}) || failure.err == nil {
		t.Fatalf("expected refused config reload, command: %#v, result: %#v", m.command, failure)
	}
	m.Update(failure)
	menuContains(t, m.View(), "Couldn't apply the edited settings: settings.json: excerpt_bytes: invalid value", "d details")
	menuKey(m, 'd')
	menuContains(t, m.View(), "Nothing applied.", "settings.json: excerpt_bytes: invalid value")
	menuSpecial(m, tea.KeyEscape)
	m.Update(m.data)
	if rows = m.rows(); len(rows) < 2 || rows[1].value != "settings.json: excerpt_bytes: invalid value" {
		t.Fatal("reload problem wasn't retained as the first row below Apply")
	}

	applied := menuConfigFixture(t)
	applied.Entries[0].Saved = "Hand-edited room"
	m.executable = menuConfigCommand(t, applied)
	menuEnter(t, m, "apply-edited-settings")
	_, refreshed := m.Update(tuiCommandResult{})
	if strings.Contains(m.View(), "Applied the edited settings.") {
		t.Fatal("Apply finished before refreshing Settings")
	}
	if refreshed == nil {
		t.Fatal("successful Apply didn't request a fresh snapshot")
	}
	m.Update(refreshed())
	menuContains(t, m.View(), "Applied the edited settings.", "Hand-edited room")
	if len(m.settingsProblems) != 0 || strings.Contains(m.View(), "[Apply]") {
		t.Fatal("applied settings retained the old refusal")
	}
}
