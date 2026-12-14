package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
	tea "github.com/charmbracelet/bubbletea"
)

func TestMenuHelpOffersAnExplicitUpdateCheck(t *testing.T) {
	m := menuFixture(t)
	m.tab = helpTab
	m.data.version.Manager.Version = "1.2.0"
	m.data.version.Manager.Channel = "dev"
	if row := menuRow(t, m, "version"); row.value != "1.2.0 (dev) · this room runs 1.2.0" {
		t.Errorf("Version value = %q", row.value)
	}
	if row := menuRow(t, m, "update"); row.name != "Check for updates" || row.value != "" || !row.action || row.enter == nil {
		t.Fatalf("check row = %+v", row)
	}
	m.executable = testCommand(t, commandFixture{Exit: 1, Cases: []commandFixtureCase{
		{Contains: "update --check", Output: "teamup: 1.2.0 → 1.3.0 available\n"},
	}})
	m.Update(runMenuCommand(t, menuEnter(t, m, "update")))
	if m.result != "Teamup 1.3.0 is available." {
		t.Errorf("check result = %q", m.result)
	}
	if row := menuRow(t, m, "update"); row.name != "Update to 1.3.0" || row.value != "1.3.0 available" {
		t.Fatalf("update row = %+v", row)
	}
}

func TestMenuHelpUpdateConfirmationNamesTheFolderAndRoomState(t *testing.T) {
	for _, state := range []string{"running", "not_running"} {
		t.Run(state, func(t *testing.T) {
			m := menuFixture(t)
			m.cwd = filepath.Join(m.cwd, "Sample project")
			m.tab = helpTab
			m.data.room.State = state
			m.data.version.Manager.Version = "1.2.0"
			m.data.version.Manager.Channel = "stable"
			m.data.room.Updates = []updateNotice{{Part: "teamup", Installed: "1.2.0", Newest: "1.3.0"}}
			menuEnter(t, m, "update")
			update := "Update Sample project to 1.3.0? Its room uses it when it next starts."
			channel := "Switch to dev and update Sample project? Its room uses the new version when it next starts."
			if state == "running" {
				update = "Update Sample project to 1.3.0? Its room stops while it updates, then starts again."
				channel = "Switch to dev and update Sample project? Its room stops while it updates, then starts again."
			}
			if m.dialog == nil || m.dialog.title != update {
				t.Errorf("update confirmation = %+v, want %q", m.dialog, update)
			}
			m.closeDialog()
			menuEnter(t, m, "channel")
			menuSpecial(m, tea.KeyDown)
			menuSpecial(m, tea.KeyEnter)
			if m.dialog == nil || m.dialog.title != channel {
				t.Errorf("channel confirmation = %+v, want %q", m.dialog, channel)
			}
			m.closeDialog()
			menuEnter(t, m, "channel")
			cmd := menuSpecial(m, tea.KeyEnter)
			if m.dialog != nil || cmd != nil || m.result != "Already on stable. Use Check for updates to look for a newer release." {
				t.Errorf("selecting the current channel: dialog=%+v command=%t result=%q", m.dialog, cmd != nil, m.result)
			}
		})
	}
}

func TestMenuHelpKeepsTheExplicitCheckAnswer(t *testing.T) {
	for _, test := range []struct {
		name, output, value, notice string
	}{
		{"current", "teamup: up to date (1.2.0)", "Up to date (1.2.0)", "Teamup is up to date."},
		{"no release", "teamup: no dev release for this computer", "No release for this computer", "No dev release for this computer."},
		{"source", "teamup: built from source (dev); no release check", "Built from source", "This Teamup is built from source, so it isn't checked for releases."},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := menuFixture(t)
			m.tab = helpTab
			m.data.version.Manager.Version = "1.2.0"
			m.data.version.Manager.Channel = "dev"
			m.executable = testCommand(t, commandFixture{Default: test.output})
			cmd := menuEnter(t, m, "update")
			menuContains(t, m.View(), "Checking for updates…")
			m.Update(runMenuCommand(t, cmd))
			if m.result != test.notice || menuRow(t, m, "update").value != test.value {
				t.Fatalf("result=%q, row=%+v", m.result, menuRow(t, m, "update"))
			}

			snapshot := m.data
			snapshot.helpCheckSequence = m.helpCheckSequence
			snapshot.room.Updates = []updateNotice{}
			m.Update(snapshot)
			if row := menuRow(t, m, "update"); row.name != "Check for updates" || row.value != test.value {
				t.Fatalf("empty status updates replaced the check answer: %+v", row)
			}
			snapshot.room.Updates = []updateNotice{{Part: "core", Newest: "2.0.0"}}
			m.Update(snapshot)
			if row := menuRow(t, m, "update"); row.name != "Check for updates" || row.value != test.value {
				t.Fatalf("a core update replaced the check answer: %+v", row)
			}

			m.executable = testCommand(t, commandFixture{Exit: 1, Stderr: "teamup: couldn't check the dev releases: offline\n"})
			m.Update(runMenuCommand(t, menuEnter(t, m, "update")))
			if m.result != "Couldn't check for updates: offline" || menuRow(t, m, "update").value != test.value {
				t.Fatalf("failed check result=%q, row=%+v", m.result, menuRow(t, m, "update"))
			}

			snapshot.room.Updates = []updateNotice{{Part: "teamup", Newest: "2.0.0"}}
			m.Update(snapshot)
			if row := menuRow(t, m, "update"); row.name != "Update to 2.0.0" || row.value != "2.0.0 available" {
				t.Fatalf("status with a new release: %+v", row)
			}
			snapshot.room.Updates = nil
			snapshot.room.Release = &releaseDifference{Installed: "1.1.0", Teamup: "1.2.0"}
			m.Update(snapshot)
			if row := menuRow(t, m, "update"); row.name != "Update to 1.2.0" || row.value != "this room runs 1.1.0" {
				t.Fatalf("status with a room version mismatch: %+v", row)
			}
			if row := menuRow(t, m, "version"); row.value != "1.2.0 (dev) · this room runs 1.1.0" {
				t.Fatalf("Version value = %q", row.value)
			}
			snapshot.room.Release = nil
			m.Update(snapshot)
			if row := menuRow(t, m, "update"); row.name != "Check for updates" || row.value != "" {
				t.Fatalf("the superseded answer returned: %+v", row)
			}
		})
	}
}

func TestMenuHelpClosesUpdateConfirmationWhenTargetChanges(t *testing.T) {
	m := menuFixture(t)
	m.tab = helpTab
	m.data.version.Manager.Version = "1.2.0"
	m.data.room.Updates = []updateNotice{{Part: "teamup", Newest: "1.3.0"}}
	menuEnter(t, m, "update")
	if m.dialog == nil {
		t.Fatal("update confirmation didn't open")
	}
	snapshot := m.data
	snapshot.room.Updates = []updateNotice{{Part: "teamup", Newest: "1.4.0"}}
	m.Update(snapshot)
	if m.dialog != nil || menuRow(t, m, "update").name != "Update to 1.4.0" {
		t.Fatalf("target changed but update confirmation stayed open: %+v", m.dialog)
	}
}

func TestMenuHelpUsesCurrentRoomStateAfterExternalStop(t *testing.T) {
	for _, action := range []struct {
		row, stoppedQuestion, result, update string
	}{
		{"update", "Its room uses it when it next starts.", "Updated to 1.3.0. The room uses it when it next starts.", "update"},
		{"channel", "Its room uses the new version when it next starts.", "Now on dev. Quit and reopen the menu to use the new version.", "update --channel dev"},
	} {
		for _, timing := range []string{"before confirmation", "after confirmation"} {
			t.Run(action.row+"/"+timing, func(t *testing.T) {
				m := menuFixture(t)
				if _, err := project.Init(context.Background(), m.cwd); err != nil {
					t.Fatal(err)
				}
				m.tab = helpTab
				m.data.version.Manager.Version = "1.2.0"
				m.data.version.Manager.Channel = "stable"
				m.data.room.Updates = []updateNotice{{Part: "teamup", Newest: "1.3.0"}}
				m.executable = testCommand(t, commandFixture{Exit: 1, Cases: []commandFixtureCase{
					{Contains: "web status --json", Output: `{"state":"running","listen":"127.0.0.1:44581"}`},
					{Contains: action.update, Output: "updated"},
				}})
				// Help keeps its running snapshot throughout. For a stop after the
				// question, report running once, then inspect the stopped room.
				questionEnd := action.stoppedQuestion
				m.inspectHelpRoom = inspectHelpRoomRunning
				if timing == "after confirmation" {
					questionEnd = "Its room stops while it updates, then starts again."
					m.inspectHelpRoom = func(context.Context, string) (bool, error) { return true, nil }
				}
				menuEnter(t, m, action.row)
				if action.row == "channel" {
					menuSpecial(m, tea.KeyDown)
					menuSpecial(m, tea.KeyEnter)
				}
				if m.dialog == nil || !strings.HasSuffix(m.dialog.title, questionEnd) {
					t.Fatalf("confirmation with a stale running snapshot: %+v", m.dialog)
				}
				m.inspectHelpRoom = inspectHelpRoomRunning
				menuSpecial(m, tea.KeyRight)
				result := runMenuCommand(t, menuSpecial(m, tea.KeyEnter))
				m.Update(result)
				want := action.result + " Restart the web page server to load the new page."
				if result.err != nil || result.output != "updated" || m.result != want {
					t.Fatalf("stopped update: %+v, notice %q", result, m.result)
				}
			})
		}
	}
}

func TestMenuHelpRequiresRestartConsentIfRoomStartsAfterConfirmation(t *testing.T) {
	m := menuFixture(t)
	m.tab = helpTab
	m.data.version.Manager.Version = "1.2.0"
	m.data.room.Updates = []updateNotice{{Part: "teamup", Newest: "1.3.0"}}
	m.executable = testCommand(t, commandFixture{Default: "unexpected command", Cases: []commandFixtureCase{
		{Contains: "web status --json", Output: `{"state":"running","listen":"127.0.0.1:44581"}`},
	}})
	m.inspectHelpRoom = func(context.Context, string) (bool, error) { return false, nil }
	menuEnter(t, m, "update")
	m.inspectHelpRoom = func(context.Context, string) (bool, error) { return true, nil }
	menuSpecial(m, tea.KeyRight)
	result := runMenuCommand(t, menuSpecial(m, tea.KeyEnter))
	m.Update(result)
	if result.err == nil || result.output != "" ||
		m.result != "Couldn't update to 1.3.0: the room started after you opened the confirmation. Choose the update again to confirm a restart." {
		t.Fatalf("update without consent to restart: %+v, notice %q", result, m.result)
	}
}
