package main

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/httpapi"
	tea "github.com/charmbracelet/bubbletea"
)

func menuConfigFixture(t *testing.T) httpapi.ConfigDocument {
	t.Helper()
	var fixture httpapi.ConfigDocument
	raw := `{"entries":[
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
	m.Update(tuiCommandResult{})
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
