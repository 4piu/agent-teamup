package main

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func menuFixture(t *testing.T) *tuiModel {
	t.Helper()
	m := &tuiModel{
		cwd: t.TempDir(), executable: "private-launcher-path", width: 120, height: 36,
		noColor: true, input: textinput.New(), groups: map[string]bool{"Room": true},
		data: tuiSnapshot{room: tuiRoomStatus{State: "running"}},
	}
	m.inspectHelpRoom = func(context.Context, string) (bool, error) { return m.roomState() == "running", nil }
	return m
}

func menuKey(m *tuiModel, r rune) tea.Cmd {
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	return cmd
}

func menuSpecial(m *tuiModel, key tea.KeyType) tea.Cmd {
	_, cmd := m.Update(tea.KeyMsg{Type: key})
	return cmd
}

func menuContains(t *testing.T, view string, phrases ...string) {
	t.Helper()
	for _, phrase := range phrases {
		if !strings.Contains(view, phrase) {
			t.Errorf("missing %q in:\n%s", phrase, view)
		}
	}
}

func menuRow(t *testing.T, m *tuiModel, id string) tuiRow {
	t.Helper()
	for _, row := range m.rows() {
		if row.id == id {
			return row
		}
	}
	t.Fatalf("row %q missing:\n%s", id, m.View())
	return tuiRow{}
}

func menuEnter(t *testing.T, m *tuiModel, id string) tea.Cmd {
	t.Helper()
	_ = menuRow(t, m, id)
	m.selectRow(id)
	return menuSpecial(m, tea.KeyEnter)
}

func TestMenuWidthAndColour(t *testing.T) {
	m := menuFixture(t)
	m.cwd = "/work/界界 terminal project"
	for _, size := range []struct {
		width, height int
		tabs, footer  string
		side          bool
	}{
		{120, 36, "[Room]", tuiKeys, true},
		{90, 24, "[Room]", tuiKeys, false},
		{60, 15, "‹ Room ›", tuiKeys, false},
		{58, 14, "‹ Room ›", "Enter change · q quit", false},
		{40, 10, "‹ Room ›", "Enter change · q quit", false},
		{39, 10, "", "", false},
		{120, 9, "", "", false},
	} {
		m.Update(tea.WindowSizeMsg{Width: size.width, Height: size.height})
		plain := m.View()
		m.noColor = false
		coloured := m.View()
		m.noColor = true
		if got := ansi.Strip(coloured); got != plain {
			t.Errorf("%d columns: ANSI changed layout", size.width)
		}
		for _, line := range strings.Split(plain, "\n") {
			if ansi.StringWidth(line) > size.width {
				t.Errorf("%d columns: wide line %q", size.width, line)
			}
		}
		if size.tabs == "" {
			if plain != "Make the terminal larger (40×10)" {
				t.Errorf("tiny menu: %q", plain)
			}
			continue
		}
		menuContains(t, plain, "Teamup ·", "● Running", size.tabs, size.footer, "> Room")
		if strings.Contains(plain, "│") != size.side {
			t.Errorf("%d columns: incorrect help panel", size.width)
		}
		if got := len(strings.Split(plain, "\n")); got != size.height {
			t.Errorf("height %d, want %d", got, size.height)
		}
	}
}

func TestMenuAddressBlockKeepsOneSelection(t *testing.T) {
	m := menuFixture(t)
	addresses := []string{"http://127.0.0.1:40301/", "http://192.0.2.20:40301/", "http://198.51.100.10:40301/"}
	m.data.web = tuiWebStatus{State: "running", Listen: "0.0.0.0:40301", Address: addresses[0], Addresses: addresses}
	m.selectRow("address")
	lines := strings.Split(m.View(), "\n")
	menuContains(t, lines[0], "0.0.0.0:40301")
	for i, line := range lines {
		column := strings.Index(line, addresses[0])
		if column < 0 {
			continue
		}
		if !strings.Contains(line, "> Address") {
			t.Fatalf("address block begins on the wrong row: %q", line)
		}
		wantColumn := ansi.StringWidth(line[:column])
		for j, address := range addresses[1:] {
			continuation := lines[i+j+1]
			prefix, _, found := strings.Cut(continuation, address)
			if got := ansi.StringWidth(prefix); !found || got != wantColumn {
				t.Errorf("%q starts at column %d, want %d", address, got, wantColumn)
			}
		}
		break
	}
	menuContains(t, strings.Join(lines, "\n"), addresses...)
	menuSpecial(m, tea.KeyDown)
	menuContains(t, m.View(), "> Pairing code")
}

func TestMenuScrollsEntireAddressBlock(t *testing.T) {
	m := menuFixture(t)
	m.width, m.height = 90, 16
	var addresses []string
	for i := 1; i <= 25; i++ {
		addresses = append(addresses, "http://192.0.2."+strconv.Itoa(i)+":40301/")
	}
	m.data.web = tuiWebStatus{State: "running", Listen: "0.0.0.0:40301", Address: addresses[0], Addresses: addresses}
	m.selectRow("listen")
	m.View()

	for _, step := range []struct {
		key tea.KeyType
		end string
	}{
		{tea.KeyDown, "pairing"},
		{tea.KeyUp, "listen"},
	} {
		seen := make(map[string]bool)
		for range len(addresses) + 2 {
			menuSpecial(m, step.key)
			view := m.View()
			if *m.selection() == step.end {
				break
			}
			if *m.selection() != "address" {
				t.Fatalf("selected %q while scrolling the Address block", *m.selection())
			}
			menuContains(t, view, "> ")
			for _, address := range addresses {
				seen[address] = seen[address] || strings.Contains(view, address)
			}
		}
		if *m.selection() != step.end {
			t.Fatalf("selected %q after scrolling, want %q", *m.selection(), step.end)
		}
		for _, address := range addresses {
			if !seen[address] {
				t.Errorf("%s was hidden while scrolling %s", address, step.key)
			}
		}
	}
}

func TestMenuRefreshSelectionAndReadFailure(t *testing.T) {
	m := menuFixture(t)
	m.tab = agentsTab
	m.data.agents = []tuiAgent{{ID: "one", Name: "First"}, {ID: "two", Name: "Second"}}
	m.selectRow("two")
	next := m.data
	next.agents = []tuiAgent{{ID: "new", Name: "New"}, {ID: "one", Name: "First"}, {ID: "two", Name: "Renamed"}}
	m.Update(next)
	if index := m.rowIndex(m.rows()); index != 2 {
		t.Fatalf("selected row %d after refresh", index)
	}

	failed := next
	failed.agentsErr = errors.New("teamup: test agent read failed")
	m.Update(failed)
	menuContains(t, m.View(), "Couldn't read agents: test agent read failed")
	m.tab = roomTab
	menuContains(t, m.View(), "Web page server")
	m.Update(next)
	m.tab = agentsTab
	if index := m.rowIndex(m.rows()); index != 2 {
		t.Fatalf("selection lost after failed read: %d", index)
	}
}

func TestMenuFirstFrameWaitsForReadValues(t *testing.T) {
	t.Chdir(t.TempDir())
	executable := testCommand(t, commandFixture{Exit: 1, Cases: []commandFixtureCase{
		{Contains: "web status --json", Output: `{"state":"running","address":"http://127.0.0.1:8000/","addresses":["http://127.0.0.1:8000/"],"listen":"127.0.0.1:8000"}`},
		{Contains: "status --json", Output: `{"state":"running"}`},
	}})
	m := newTUIModel(executable)
	m.width, m.height, m.noColor, m.hideBrowser = 120, 36, true, false
	reads := m.Init()().(tea.BatchMsg)
	roomRows := []string{"Room", "Web page server", "Listening on", "Address", "Pairing code", "Room name", "Auto start and stop", "Stop the room after", "Agents"}
	for tab, names := range [][]string{roomRows, {""}, {""}, {""}, {"Version", "Release channel"}} {
		m.tab = tuiTab(tab)
		frame := m.View()
		if names[0] == "" {
			rows := m.rows()
			if len(rows) != 1 || rows[0].name != "" || rows[0].value != "…" {
				t.Errorf("%s: want one unnamed pending row, got %+v", tabNames[tab], rows)
			}
		}
		for _, name := range names {
			hasPendingValue := false
			for _, line := range strings.Split(frame, "\n") {
				body, _, _ := strings.Cut(line, "│")
				body = strings.TrimPrefix(strings.TrimSpace(body), "> ")
				if strings.Join(strings.Fields(body), " ") == strings.TrimSpace(name+" …") {
					hasPendingValue = true
					break
				}
			}
			if !hasPendingValue {
				t.Errorf("%s: %q has no pending value in:\n%s", tabNames[tab], name, frame)
			}
		}
		for _, row := range m.rows() {
			m.selectRow(row.id)
			if cmd := menuSpecial(m, tea.KeyEnter); cmd != nil || m.cancel != nil || m.dialog != nil {
				t.Fatalf("%s: pending row %q accepted Enter", tabNames[tab], row.id)
			}
		}
		if strings.Contains(frame, "[Start]") || strings.Contains(frame, "[Stop]") || strings.Contains(frame, "Stopped") {
			t.Errorf("%s: first frame showed a button or stopped state", tabNames[tab])
		}
	}
	m.tab = roomTab
	_, dependentReads := m.Update(reads[0]())
	if dependentReads == nil {
		t.Fatal("room status did not start dependent reads")
	}
	m.Update(reads[1]())
	menuContains(t, m.View(), "● Running  [Stop]", "http://127.0.0.1:8000")
	if row := menuRow(t, m, "agents"); row.value != "…" || row.enter != nil {
		t.Fatal("web status changed the pending agent row")
	}
	m.tab = agentsTab
	if rows := m.rows(); len(rows) != 1 || rows[0].value != "…" || rows[0].enter != nil {
		t.Fatal("the agent list was not still pending after web status returned")
	}
	m.tab = roomTab
	cmd := menuEnter(t, m, "web")
	if cmd == nil || strings.Join(m.command.args, " ") != "web stop" {
		t.Fatal("running web server did not offer Stop")
	}
	t.Cleanup(m.cancel)
	for _, section := range []tuiReadSection{tuiReadAgents, tuiReadConfig, tuiReadPlugins, tuiReadVersion, tuiReadHosts} {
		m.Update(tuiFirstRead{section: section})
	}
	before := m.View()
	if m.requestRefresh() == nil || m.View() != before {
		t.Fatal("refresh replaced the known values before delivering new ones")
	}
}

func TestMenuFirstReadFailureReplacesPendingValues(t *testing.T) {
	m := menuFixture(t)
	m.firstReads = tuiReadWeb | tuiReadAgents
	m.Update(tuiFirstRead{section: tuiReadWeb, snapshot: tuiSnapshot{webErr: errors.New("web status unavailable")}})
	menuContains(t, m.View(), "Couldn't read web page server status: web status unavailable")
	m.tab = agentsTab
	if rows := m.rows(); len(rows) != 1 || rows[0].value != "…" {
		t.Fatal("web read failure replaced another tab's pending values")
	}
}

func TestMenuFeedbackAndFailureDetails(t *testing.T) {
	m := menuFixture(t)
	m.invoke("Stop the room", "Room stopped.", "stop")
	t.Cleanup(m.cancel)
	menuContains(t, m.View(), "Stop the room…")
	menuSpecial(m, tea.KeyDown)
	if *m.selection() != "web" {
		t.Fatalf("navigation blocked during command: %s", *m.selection())
	}
	if cmd := menuSpecial(m, tea.KeyEnter); cmd != nil || m.result != "Still working on the last change." {
		t.Fatal("second action was not blocked")
	}
	m.Update(tuiSpinnerTick(m.generation))
	menuContains(t, m.View(), "Still working on the last change.")
	for range 7 {
		m.Update(tuiSpinnerTick(m.generation))
	}
	menuContains(t, m.View(), "| Stop the room…")
	if m.cancel == nil || m.result != "" {
		t.Fatal("second action hid the progress of the running command")
	}
	m.Update(tuiCommandResult{output: "private stdout\n", stderr: "private first error\nteamup: second error\n\n", err: errors.New("failed")})
	menuContains(t, m.View(), "Couldn't stop the room: second error", "d details")
	for _, secret := range []string{"private-launcher-path", "private stdout", "private first error", "teamup: second error"} {
		if strings.Contains(m.View(), secret) {
			t.Fatalf("details leaked before d: %q", secret)
		}
	}
	menuKey(m, 'd')
	menuContains(t, m.View(), "private stdout", "private first error", "teamup: second error", "Esc back")
	menuSpecial(m, tea.KeyEscape)
	menuKey(m, 'd')
	if m.dialog != nil || strings.Contains(m.View(), "d details") {
		t.Fatal("details remained accessible after back")
	}
}

func TestMenuCancelAndConfirmKeys(t *testing.T) {
	m := menuFixture(t)
	m.tab = helpTab
	menuEnter(t, m, "remove-project")
	menuContains(t, m.View(), "Remove Teamup from this folder?", "> [No]", "[Yes]")
	if cmd := menuSpecial(m, tea.KeyEnter); cmd != nil || m.cancel != nil {
		t.Fatal("default confirmation ran a command")
	}
	menuEnter(t, m, "remove-project")
	menuSpecial(m, tea.KeyRight)
	if cmd := menuSpecial(m, tea.KeyEscape); cmd != nil || m.cancel != nil {
		t.Fatal("escaping confirmation ran a command")
	}
	menuEnter(t, m, "remove-project")
	menuSpecial(m, tea.KeyRight)
	menuSpecial(m, tea.KeyEnter)
	if !slices.Equal(m.command.args, []string{"delete", "--yes"}) {
		t.Fatalf("remove command: %q", m.command.args)
	}
	menuSpecial(m, tea.KeyCtrlC)
	m.Update(tuiCommandResult{err: errors.New("interrupted")})
	if m.result != "Cancelled." || m.destroyed {
		t.Fatal("cancelled delete completed")
	}
	if cmd := menuKey(m, 'q'); cmd == nil {
		t.Fatal("q didn't quit")
	}
}

func TestMenuWideFrameJoinsHelpAtBothRules(t *testing.T) {
	m := menuFixture(t)
	for tab := range tabNames {
		m.tab = tuiTab(tab)
		lines := strings.Split(m.View(), "\n")
		const divider = 79
		for i, line := range lines {
			switch {
			case i == 3:
				if []rune(line)[divider] != '┬' {
					t.Errorf("%s top rule: %q", tabNames[tab], line)
				}
			case i == len(lines)-2:
				if []rune(line)[divider] != '┴' {
					t.Errorf("%s bottom rule: %q", tabNames[tab], line)
				}
			case i > 3 && i < len(lines)-2:
				if []rune(line)[divider] != '│' {
					t.Errorf("%s body row %d: %q", tabNames[tab], i, line)
				}
			default:
				if strings.ContainsRune(line, '│') {
					t.Errorf("%s divider outside body on row %d: %q", tabNames[tab], i, line)
				}
			}
		}
	}
}

func TestMenuAlignsValuesAfterTheLongestName(t *testing.T) {
	m := menuFixture(t)
	m.tab = helpTab
	for _, width := range []int{120, 80, 60} {
		m.width = width
		listWidth := width
		if side := m.helpWidth(); side > 0 {
			listWidth -= side + 1
		}
		const longest = "Remove Teamup from this folder"
		valueColumn := min(4+len(longest), listWidth/2)
		for _, label := range []string{"Save a diagnostics report", longest} {
			name := ansi.Truncate(label, valueColumn-4, "…")
			want := tuiFit(name, valueColumn-4) + "  ›"
			menuContains(t, m.View(), want)
		}
	}
}

func TestMenuColoursOnlyStateWordsAndKeepsEnabledRowsPlain(t *testing.T) {
	m := menuFixture(t)
	m.noColor = false
	menuAgentFixture(m)
	m.data.agents[0].MailPaused = true
	m.tab = agentsTab
	menuContains(t, m.View(), "\x1b[32mIdle\x1b[0m · messages paused  one")

	for _, width := range []int{120, 80} {
		m.width, m.height = width, 36
		m.tab = roomTab
		m.data.config = menuConfigFixture(t)
		for i := range m.data.config.Entries {
			if m.data.config.Entries[i].Key == "display_name" {
				m.data.config.Entries[i].Saved = ""
				if width == 80 {
					m.data.config.Entries[i].Saved = nil
					m.height = 24
				}
			}
		}
		view := m.View()
		menuContains(t, view, "\x1b[32m● Running\x1b[0m  [Stop]", "\x1b[2mNot set\x1b[0m")
		for _, line := range strings.Split(view, "\n") {
			if !strings.HasSuffix(line, "\x1b[0m") {
				t.Errorf("width %d, row leaves terminal style active: %q", width, line)
			}
			for _, label := range []string{"Auto start and stop", "Stop the room after"} {
				if strings.Contains(line, label) && strings.Contains(strings.Split(line, "│")[0], "\x1b[2m") {
					t.Errorf("width %d, enabled setting is dimmed: %q", width, line)
				}
			}
		}
		m.tab = settingsTab
		menuContains(t, ansi.Strip(m.View()), "Enter opens or folds this group.")
	}
}

func TestMenuCannotConfirmWhenConsequencesDoNotFit(t *testing.T) {
	for _, width := range []int{39, 40} {
		t.Run(strconv.Itoa(width), func(t *testing.T) {
			m := menuFixture(t)
			m.tab = helpTab
			menuEnter(t, m, "remove-project")
			menuSpecial(m, tea.KeyRight)
			m.Update(tea.WindowSizeMsg{Width: width, Height: 10})
			menuContains(t, m.View(), "Make the terminal larger")
			if strings.Contains(m.View(), "[Yes]") {
				t.Fatal("confirmation shows Yes without room for the consequences")
			}
			menuSpecial(m, tea.KeyRight)
			if cmd := menuSpecial(m, tea.KeyEnter); cmd != nil || m.cancel != nil {
				t.Fatal("hidden confirmation ran the command")
			}
			m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})
			menuContains(t, m.View(), "Remove Teamup from this folder?", "> [No]", "[Yes]")
		})
	}
}

func TestMenuReportsSuccessfulDeleteWhenCancellationArrivesFirst(t *testing.T) {
	m := menuFixture(t)
	m.tab = helpTab
	menuEnter(t, m, "remove-project")
	menuSpecial(m, tea.KeyRight)
	menuSpecial(m, tea.KeyEnter)
	menuSpecial(m, tea.KeyCtrlC)
	_, quit := m.Update(tuiCommandResult{})
	if !m.destroyed || quit == nil {
		t.Fatalf("successful delete didn't quit: result %q", m.result)
	}
	if _, ok := quit().(tea.QuitMsg); !ok {
		t.Fatal("successful delete returned a command other than quit")
	}
}
