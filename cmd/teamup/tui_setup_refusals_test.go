package main

import (
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/plugins/webserver"
	tea "github.com/charmbracelet/bubbletea"
)

func TestMenuRoomStateAndPairing(t *testing.T) {
	m := menuFixture(t)
	m.data.room.State = "not_running"
	menuContains(t, m.View(), "○ Stopped", "[Start]", "Pairing code")
	if row := menuRow(t, m, "pairing"); row.disabled != "Start the web page server first." || row.value != "—" {
		t.Fatalf("stopped pairing: %#v", row)
	}
	m.hideBrowser = true
	m.data.web = tuiWebStatus{State: "running", Address: "https://example.test/", Pairing: &webserver.Pairing{
		State: "code", Code: "TEST-CODE", Until: time.Now().Add(90 * time.Second),
	}}
	menuContains(t, m.View(), "https://example.test/", "TEST-CODE  (new code in 2 min)")
	for _, row := range m.rows() {
		if row.id == "open" {
			t.Fatal("Open in browser is visible without a display")
		}
	}
	m.tab = agentsTab
	menuContains(t, m.View(), "Agents show while the room is running.", "[Start the room]")
}

func TestMenuPairingUnavailableAndLocked(t *testing.T) {
	now := time.Date(2026, 1, 1, 15, 25, 0, 0, time.Local)
	for _, state := range []string{"locked", "unavailable"} {
		if got := tuiPairing(&webserver.Pairing{State: state, Until: now}, now); got != state+" until 15:25" {
			t.Errorf("pairing: %q", got)
		}
	}
}

func TestMenuReportsConfigurationEditedElsewhere(t *testing.T) {
	m := menuFixture(t)
	m.data.config = menuConfigFixture(t)
	menuEnter(t, m, "display_name")
	m.input.SetValue("Another name")
	menuSpecial(m, tea.KeyEnter)
	cmd := m.Update
	_, refresh := cmd(tuiCommandResult{stderr: "The configuration files were edited. Run teamup config reload first.", err: errors.New("failed")})
	if refresh == nil {
		t.Fatal("refused save didn't re-read settings")
	}
	if m.result != "The settings were changed elsewhere. Showing the current values." {
		t.Fatalf("result %q", m.result)
	}
}
