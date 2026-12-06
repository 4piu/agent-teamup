package main

import (
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func menuFixture(t *testing.T) *tuiModel {
	t.Helper()
	executable := "/bin/true"
	if runtime.GOOS == "windows" {
		executable = `C:\teamup.exe`
	}
	m := newTUIModel(executable)
	m.status = tuiStatus{
		ProjectPath: "/work/Room project", Initialized: true, CoreInstalled: true,
		Server: "running", WebUI: "http://127.0.0.1:6767/",
	}
	m.setupActive = false
	m.noColor = true
	m.agents = []tuiAction{
		{ID: "worker-member:ada", Label: "Ada", State: "Idle", Detail: "Idle", Model: "GPT-6", Managed: true, Online: true, RemoveOptions: []string{"keep", "delete"}},
		{ID: "worker-member:ian", Label: "Ian the UI Dev", State: "Working", Detail: "Working", Model: "Sonnet 5.5", Managed: true, Online: true, RemoveOptions: []string{"keep", "archive"}},
		{ID: "worker-member:ren", Label: "Ren", State: "Needs you", Detail: "Needs you", Model: "GPT-6", Managed: true, Online: true, RemoveOptions: []string{"keep"}},
	}
	m.plugins = []tuiAction{
		{ID: "plugin-id:teamup.example-bridge", Label: "teamup.example-bridge"},
		{ID: "plugin-id:teamup.session-manager", Label: "teamup.session-manager", Enabled: true},
		{ID: "plugin-id:teamup.webui", Label: "teamup.webui", Enabled: true},
	}
	m.showTab()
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

func menuSize(m *tuiModel, width, height int) string {
	m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	return m.View()
}

func menuCommandLine(executable, verb string) string {
	if runtime.GOOS == "windows" {
		executable = "'" + executable + "'"
	}
	return executable + " " + verb
}

func verifyMenuContains(t *testing.T, view string, phrases ...string) {
	t.Helper()
	for _, phrase := range phrases {
		if !strings.Contains(view, phrase) {
			t.Errorf("view lacks %q:\n%s", phrase, view)
		}
	}
}

// T-1.
func TestTerminalMenuRegions(t *testing.T) {
	m := menuFixture(t)
	for i, body := range []string{"▸ Open the room in your browser", "Name", "▸ teamup.example-bridge", "▸ Find problems"} {
		t.Run(tabNames[i], func(t *testing.T) {
			menuKey(m, rune('1'+i))
			lines := strings.Split(menuSize(m, 120, 40), "\n")
			if len(lines) != 40 {
				t.Fatalf("height = %d, want 40", len(lines))
			}
			if !strings.HasPrefix(lines[0], "Teamup · Room project") || !strings.HasSuffix(lines[0], "● Running   127.0.0.1:6767") {
				t.Errorf("status line = %q", lines[0])
			}
			for _, row := range []int{1, 3, 38} {
				if lines[row] != strings.Repeat("─", 120) {
					t.Errorf("rule row %d = %q", row+1, lines[row])
				}
			}
			tabs := tabNames
			tabs[i] = "[" + tabs[i] + "]"
			if lines[2] != strings.Join(tabs[:], "   ") || lines[39] != "↑↓ move · Enter choose · Tab next tab · ? keys · q quit" {
				t.Errorf("tabs %q or footer %q incorrect", lines[2], lines[39])
			}
			verifyMenuContains(t, strings.Join(lines[4:38], "\n"), body)
		})
	}
}

// T-2.
func TestTerminalMenuMinimumSize(t *testing.T) {
	m := newTUIModel(testCommand(t, commandFixture{Exit: 1}))
	m.Update(tea.WindowSizeMsg{Width: 39, Height: 10})
	if got := m.View(); strings.TrimSpace(got) != "Make the terminal larger (40×10)" {
		t.Fatalf("small terminal view = %q", got)
	}
}

func TestTerminalMenuSizeBounds(t *testing.T) {
	for _, size := range [][2]int{{140, 45}, {100, 30}, {90, 30}, {79, 24}, {60, 24}, {60, 15}, {40, 10}, {39, 10}, {40, 9}, {11, 10}} {
		width, height := size[0], size[1]
		t.Run(fmt.Sprintf("%dx%d", width, height), func(t *testing.T) {
			for _, screen := range []struct {
				name string
				open func(*tuiModel)
			}{
				{"Home", func(*tuiModel) {}},
				{"Agents", func(m *tuiModel) { menuKey(m, '2') }},
				{"Plugins", func(m *tuiModel) { menuKey(m, '3') }},
				{"Help", func(m *tuiModel) { menuKey(m, '4') }},
				{"actions", func(m *tuiModel) { menuKey(m, '2'); menuSpecial(m, tea.KeyEnter) }},
				{"confirm", func(m *tuiModel) { menuKey(m, 'o') }},
				{"output", func(m *tuiModel) {
					m.screen = screenOutput
					m.output.WriteString(strings.Repeat("入力👩‍💻 界 ", 35))
				}},
				{"form", func(m *tuiModel) {
					m.startForm("worker-model", "model [reasoning-effort]")
					m.input.SetValue(strings.Repeat("入力", 45))
				}},
				{"typed confirm", func(m *tuiModel) { m.setAction(pluginToggle(m.plugins[1])) }},
				{"setup", func(m *tuiModel) { m.setupActive = true; m.showTab() }},
			} {
				t.Run(screen.name, func(t *testing.T) {
					m := menuFixture(t)
					m.noColor = false
					m.status.ProjectPath = "/work/" + strings.Repeat("入力👩‍💻", 40)
					m.agents[0].Label = strings.Repeat("世界", 50)
					m.agents[0].Model = strings.Repeat("模型", 40)
					m.plugins[0].Label = strings.Repeat("外部", 40)
					m.executable = "/work/" + strings.Repeat("界", 70)
					screen.open(m)
					lines := strings.Split(menuSize(m, width, height), "\n")
					if len(lines) > height {
						t.Fatalf("got %d lines in height %d", len(lines), height)
					}
					for i, row := range lines {
						if cells := ansi.StringWidth(row); cells > width {
							t.Errorf("line %d has %d cells in width %d: %q", i+1, cells, width, row)
						}
					}
					if width < 40 || height < 10 {
						want := ansi.Truncate("Make the terminal larger (40×10)", width, "")
						if len(lines) != 1 || lines[0] != want {
							t.Fatalf("below minimum: %q, want %q", lines, want)
						}
					}
				})
			}
		})
	}
}

// T-3 and T-4.
func TestTerminalMenuPanelAndFormResize(t *testing.T) {
	m := menuFixture(t)
	menuKey(m, '2')
	menuKey(m, 'j')
	menuSpecial(m, tea.KeyEnter)
	view := menuSize(m, 120, 40)
	verifyMenuContains(t, view, "Name", "State", "Model", "┌", "Pause messages")
	var panelRows []string
	for _, line := range strings.Split(view, "\n") {
		if _, right, ok := strings.Cut(line, "│"); ok {
			panelRows = append(panelRows, strings.TrimSpace(strings.TrimSuffix(right, "│")))
		}
	}
	wantRows := []string{"Ian the UI Dev", "▸ Pause messages", "Start", "Stop", "Clear", "Compact", "Stop current task", "Change model", "Remove"}
	if !reflect.DeepEqual(panelRows, wantRows) {
		t.Fatalf("panel rows = %q, want %q", panelRows, wantRows)
	}
	if strings.Contains(view, "Where") {
		t.Fatal("unexpected Where column")
	}
	for range 6 {
		menuKey(m, 'j')
	}
	view = menuSize(m, 90, 30)
	verifyMenuContains(t, view, "▸ Change model")
	if title := strings.Split(view, "\n")[4]; title != "Ian the UI Dev" {
		t.Fatalf("narrow panel title = %q", title)
	}
	if strings.Contains(view, "Enter a model") {
		t.Fatal("the narrow panel still includes the model description")
	}
	if strings.Contains(view, "Name") || strings.Contains(view, "┌") {
		t.Fatal("the narrow panel must replace the table")
	}
	menuSpecial(m, tea.KeyEnter)
	menuKey(m, 'g')
	view = menuSize(m, 60, 20)
	verifyMenuContains(t, view, "‹ Agents ›", "model [reasoning-effort]", "> g")
	menuSpecial(m, tea.KeyEsc)
	verifyMenuContains(t, m.View(), "▸ Change model")
	menuSpecial(m, tea.KeyEsc)
	view = m.View()
	verifyMenuContains(t, view, "▸ Ian the UI Dev")
	if strings.Contains(view, "Model") || strings.Contains(view, "Sonnet") {
		t.Fatal("a terminal under 80 cells must hide the Model column")
	}
}

func TestTerminalMenuOutputResizeAndScroll(t *testing.T) {
	m := menuFixture(t)
	m.result, m.screen = "Completed successfully.", screenResult
	for i := range 30 {
		fmt.Fprintf(&m.output, "line %02d %s\n", i, strings.Repeat("ready ", 8))
	}
	m.followOutput = true
	view := menuSize(m, 60, 15)
	verifyMenuContains(t, view, "Completed successfully.", "line 29")
	if strings.Contains(view, "line 00") {
		t.Fatal("output initially scrolled to the beginning")
	}
	for range 80 {
		menuSpecial(m, tea.KeyUp)
	}
	verifyMenuContains(t, m.View(), "line 00")
	view = menuSize(m, 120, 40)
	verifyMenuContains(t, view, "Completed successfully.", "line 00", "line 29")
	menuSpecial(m, tea.KeyEsc)
	if m.screen != screenHome {
		t.Fatalf("result returned to screen %d", m.screen)
	}
}

// T-5.
func TestTerminalMenuHomeStates(t *testing.T) {
	m := menuFixture(t)
	m.cwd = t.TempDir()
	m.status = tuiStatus{ProjectPath: m.cwd}
	m.setupActive, m.setupIndex = true, 0
	m.showTab()
	view := menuSize(m, 120, 40)
	verifyMenuContains(t, view, "Not set up", "→ Initialise this folder", "· Install the core", "· Connect coding tools", "· Start the server", "· Open the Web UI")
	menuKey(m, 's')
	view = m.View()
	verifyMenuContains(t, view, "Setup summary", "– Initialise this folder", "– Install the core   needs step 1", "– Connect coding tools   needs step 1", "– Start the server   needs step 1", "– Open the Web UI   needs step 1", "Enter: continue")
	menuSpecial(m, tea.KeyEnter)
	verifyMenuContains(t, m.View(), "Setup guide", "→ Initialise this folder")

	m = menuFixture(t)
	verifyMenuContains(t, m.View(), "Stop the room")
	menuKey(m, 'o')
	verifyMenuContains(t, m.View(), "Confirm command", menuCommandLine(m.executable, "open"))
	menuSpecial(m, tea.KeyEsc)
	m.status.Server = "stopped"
	view = menuSize(m, 60, 20)
	verifyMenuContains(t, view, "○ Stopped", "Start the room", "Start the room first")
	menuSpecial(m, tea.KeyEnter)
	if m.screen != screenHome {
		t.Fatal("disabled Open took action")
	}
	menuKey(m, 'a')
	menuKey(m, 'j')
	verifyMenuContains(t, m.View(), "Create an agent in the room page", "Start the room first")
	menuSpecial(m, tea.KeyEnter)
	if m.screen != screenSelect {
		t.Fatal("disabled Create took action")
	}
}

func TestTerminalMenuNonrunningRoomAgents(t *testing.T) {
	for _, state := range []string{"stopped", "starting", "stopping", "unknown"} {
		t.Run(state, func(t *testing.T) {
			m := menuFixture(t)
			status := m.status
			status.Server = state
			m.Update(tuiSnapshot{status: status, plugins: m.plugins})

			home := menuSize(m, 120, 40)
			verifyMenuContains(t, home, "Agents   Shown while the room is running.")
			if strings.Contains(home, "No agents yet") || strings.Contains(home, "0 online") {
				t.Fatal("unavailable agents are shown as an empty catalog on Home")
			}

			menuKey(m, '2')
			agents := m.View()
			verifyMenuContains(t, agents, "Agents show while the room is running.", "▸ + Add an agent")
			if strings.Contains(agents, "No agents yet") || strings.Contains(agents, "Ian the UI Dev") {
				t.Fatal("unavailable agents are shown as a stale or empty catalog")
			}
			menuKey(m, 'j')
			menuSpecial(m, tea.KeyEnter)
			verifyMenuContains(t, m.View(), "Connect a coding tool", "Create an agent in the room page")
			if state == "stopped" {
				verifyMenuContains(t, m.View(), "Start the room first")
			}
		})
	}
}

func TestTerminalMenuFailedSetupPrerequisite(t *testing.T) {
	m := newTUIModel(testCommand(t, commandFixture{Exit: 1}))
	m.cwd = t.TempDir()
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	menuSpecial(m, tea.KeyEnter)
	m.screen = screenOutput
	m.Update(childEvent{done: true, err: errors.New("initialisation failed")})
	verifyMenuContains(t, m.View(), "Failed: initialisation failed")
	menuSpecial(m, tea.KeyEnter)
	verifyMenuContains(t, m.View(), "Setup summary", "– Start the server   needs step 1")
	menuSpecial(m, tea.KeyEnter)
	verifyMenuContains(t, m.View(), "→ Initialise this folder")
}

// T-6.
func TestTerminalMenuHomeSummary(t *testing.T) {
	m := menuFixture(t)
	for _, a := range []tuiAction{
		{Label: "Zed", State: "Working", Detail: "Working"},
		{Label: "Bea", State: "Needs you", Detail: "Needs you"},
		{Label: "Ben", State: "Offline", Detail: "Offline"},
		{Label: "Yara", State: "Offline", Detail: "Offline"},
	} {
		m.agents = append(m.agents, a)
	}
	view := menuSize(m, 120, 40)
	previous := -1
	for _, row := range []string{"Bea", "Ren", "Ian the UI Dev", "Zed", "Ada", "… 2 more in Agents"} {
		index := strings.Index(view, row)
		if index <= previous {
			t.Errorf("missing or out of order: %q in\n%s", row, view)
		}
		previous = index
	}
	if strings.Contains(view, "Ben") || strings.Contains(view, "Yara") {
		t.Fatal("more than five agents in summary")
	}
	view = menuSize(m, 60, 15)
	verifyMenuContains(t, view, "Agents   3 online · 2 need you")
	if strings.Contains(view, "Ian the UI Dev") {
		t.Fatal("summary did not collapse at height 15")
	}
	m.agents = nil
	verifyMenuContains(t, menuSize(m, 60, 20), "No agents yet. Add one with a.")
}

func TestTerminalMenuHomeNeedsYouWording(t *testing.T) {
	m := menuFixture(t)
	for _, want := range []string{"Agents   3 online · 1 needs you", "Agents   3 online"} {
		for _, line := range strings.Split(menuSize(m, 120, 40), "\n") {
			if strings.HasPrefix(line, "Agents   ") && line != want {
				t.Errorf("agent summary = %q, want %q", line, want)
			}
		}
		verifyMenuContains(t, m.View(), want)
		m.agents[2].State = "Idle"
	}
}

// T-7.
func TestTerminalMenuKeys(t *testing.T) {
	m := menuFixture(t)
	for _, key := range []struct {
		key tea.KeyType
		tab tuiTab
	}{{tea.KeyTab, agentsTab}, {tea.KeyRight, pluginsTab}, {tea.KeyShiftTab, agentsTab}, {tea.KeyLeft, homeTab}, {tea.KeyLeft, helpTab}, {tea.KeyRight, homeTab}} {
		menuSpecial(m, key.key)
		if m.tab != key.tab {
			t.Errorf("%s ended on %s", key.key, tabNames[m.tab])
		}
	}
	for tab := range tabNames {
		for _, shortcut := range []struct {
			key  rune
			want string
		}{{'o', menuCommandLine(m.executable, "open")}, {'a', "Create an agent in the room page"}, {'s', menuCommandLine(m.executable, "stop")}} {
			menuKey(m, rune('1'+tab))
			menuKey(m, shortcut.key)
			verifyMenuContains(t, m.View(), shortcut.want)
			if m.tab != tuiTab(tab) {
				t.Fatalf("%q changed tabs", shortcut.key)
			}
			menuSpecial(m, tea.KeyEsc)
		}
	}
	menuKey(m, '3')
	menuKey(m, 'j')
	menuSpecial(m, tea.KeyUp)
	menuSpecial(m, tea.KeyDown)
	menuKey(m, 'k')
	menuSpecial(m, tea.KeySpace)
	if !reflect.DeepEqual(m.action.Argv, []string{"plugin", "enable", "teamup.example-bridge"}) || m.screen != screenConfirm {
		t.Fatalf("Space did not propose enable: %v", m.action)
	}
	menuSpecial(m, tea.KeyEsc)
	menuSpecial(m, tea.KeyEnter)
	if !reflect.DeepEqual(m.action.Argv, []string{"plugin", "configure", "teamup.example-bridge"}) || m.screen != screenConfirm {
		t.Fatalf("Enter did not propose Configure: %v", m.action)
	}
	menuSpecial(m, tea.KeyEsc)
	menuSpecial(m, tea.KeyEsc)
	if m.tab != pluginsTab || m.screen != screenHome {
		t.Fatal("Escape on a tab changed state")
	}
	menuKey(m, '?')
	verifyMenuContains(t, m.View(), "Ctrl+C   cancel command or quit")
	menuKey(m, '2')
	if m.tab != pluginsTab || m.showHelp {
		t.Fatal("the first key should dismiss the keys overlay")
	}
	menuKey(m, '2')
	menuSpecial(m, tea.KeyEnter)
	menuSpecial(m, tea.KeyRight)
	menuSpecial(m, tea.KeyTab)
	if m.tab != agentsTab || m.screen != screenSelect {
		t.Fatal("navigation keys escaped the worker panel")
	}
	menuKey(m, '4')
	if m.tab != helpTab || m.screen != screenHome {
		t.Fatal("shortcut did not change tabs from the panel")
	}
	m.startForm("worker-model", "model [reasoning-effort]")
	menuKey(m, 'q')
	if m.screen != screenForm || m.input.Value() != "q" {
		t.Fatal("q must be a plain character when editing a form")
	}
	if cmd := menuSpecial(m, tea.KeyCtrlC); cmd == nil {
		t.Fatal("Ctrl+C without a child should quit")
	} else if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("Ctrl+C without a child did not return Quit")
	}
	menuSpecial(m, tea.KeyEsc)
	if cmd := menuKey(m, 'q'); cmd == nil {
		t.Fatal("q outside a form should quit")
	} else if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("q outside a form did not return Quit")
	}
	for _, key := range []tea.KeyType{tea.KeyEnter, tea.KeyEsc} {
		m.setupActive = true
		m.tab, m.setupIndex = homeTab, 2
		m.showTab()
		m.harnesses = []harnessChoice{{id: "codex", available: true, selected: true}, {id: "claude", available: true, selected: true}}
		m.harnessIndex = 0
		menuSpecial(m, tea.KeyDown)
		menuSpecial(m, tea.KeySpace)
		if m.harnesses[1].selected {
			t.Fatal("Space did not toggle the selected coding tool")
		}
		menuSpecial(m, key)
		if key == tea.KeyEnter && !reflect.DeepEqual(m.action.Argv, []string{"connector", "codex", "install"}) {
			t.Fatalf("setup applied the wrong connector: %v", m.action.Argv)
		}
	}
}

func TestTerminalMenuReadOnlyActionsStartDirectly(t *testing.T) {
	for row, verb := range []string{"check", "version", "help"} {
		t.Run(verb, func(t *testing.T) {
			m := menuFixture(t)
			m.executable = testCommand(t, commandFixture{})
			menuKey(m, '4')
			for range row {
				menuKey(m, 'j')
			}
			cmd := menuSpecial(m, tea.KeyEnter)
			if cmd == nil || m.screen != screenOutput || !reflect.DeepEqual(m.action.Argv, []string{verb}) {
				t.Fatalf("read-only %s did not start immediately", verb)
			}
			for m.runner != nil {
				_, cmd = m.Update(cmd())
			}
			verifyMenuContains(t, m.View(), "Completed successfully.")
		})
	}
}

// T-8.
func TestTerminalMenuRefreshKeepsMemberSelection(t *testing.T) {
	m := menuFixture(t)
	menuKey(m, '2')
	menuKey(m, 'j')
	old := m.agents[m.index[agentsTab]].ID
	snapshot := tuiSnapshot{status: m.status, agents: append([]tuiAction{{ID: "worker-member:abel", Label: "Abel"}}, m.agents...), plugins: m.plugins}
	m.Update(tuiSnapshot{status: m.status, agents: []tuiAction{{Label: "Couldn't read the agents", DisabledReason: "unavailable"}}, plugins: m.plugins})
	verifyMenuContains(t, m.View(), "Couldn't read the agents: unavailable")
	m.Update(snapshot)
	if got := m.agents[m.index[agentsTab]].ID; got != old {
		t.Fatalf("selected %s after refresh, want %s", got, old)
	}
	verifyMenuContains(t, m.View(), "▸ Ian the UI Dev")
}

func TestTerminalMenuRefreshClampsAfterAgentListShrinks(t *testing.T) {
	m := menuFixture(t)
	menuKey(m, '2')
	for range 3 {
		menuKey(m, 'j')
	}
	verifyMenuContains(t, m.View(), "▸ + Add an agent")
	m.Update(tuiSnapshot{status: m.status, agents: m.agents[:1], plugins: m.plugins})
	verifyMenuContains(t, m.View(), "▸ + Add an agent")
	menuKey(m, 'k')
	verifyMenuContains(t, m.View(), "▸ Ada")
}

// T-9.
func TestTerminalMenuWorkerFailureLeavesPluginsUsable(t *testing.T) {
	dir := t.TempDir()
	m := menuFixture(t)
	exe := testCommand(t, commandFixture{Exit: 2, Cases: []commandFixtureCase{
		{Contains: "agent list", Output: "worker endpoint refused\n", Exit: 1},
		{Contains: "plugin list", Output: `{"plugins":[{"plugin_id":"test.off"},{"plugin_id":"test.on"},{"plugin_id":"test.new"}]}`},
		{Contains: "plugin status", Output: `{"plugins":[{"plugin_id":"test.on","enabled":true},{"plugin_id":"test.off","enabled":false}]}`},
	}})
	m.cwd, m.executable = dir, exe
	m.Update(tuiSnapshot{status: m.status, agents: m.workerActions(), plugins: m.pluginActions()})
	menuKey(m, '2')
	verifyMenuContains(t, m.View(), "Couldn't read the agents: worker endpoint refused")
	menuKey(m, '3')
	view := m.View()
	for _, pair := range [][2]string{{"test.off", "Off"}, {"test.on", "On"}, {"test.new", "Off"}} {
		var found bool
		for _, line := range strings.Split(view, "\n") {
			found = found || (strings.Contains(line, pair[0]) && strings.HasSuffix(line, pair[1]))
		}
		if !found {
			t.Errorf("missing %s %s in:\n%s", pair[0], pair[1], view)
		}
	}
	menuSpecial(m, tea.KeySpace)
	verifyMenuContains(t, strings.Join(strings.Fields(m.View()), " "), "Confirm command", "plugin enable test.off")
}

// T-10.
func TestTerminalMenuPlainTextMatchesColour(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	if !newTUIModel(testCommand(t, commandFixture{Exit: 1})).noColor {
		t.Fatal("NO_COLOR did not disable ANSI styling")
	}
	m := menuFixture(t)
	for server, state := range map[string]string{"running": "● Running", "stopped": "○ Stopped", "starting": "◌ Starting…", "stopping": "◌ Stopping…", "unknown": "? Can't tell if the room is running"} {
		m.status.Server = server
		for i := range tabNames {
			menuKey(m, rune('1'+i))
			m.noColor = true
			plain := menuSize(m, 120, 40)
			m.noColor = false
			colored := m.View()
			if ansi.Strip(colored) != plain || colored == plain {
				t.Fatalf("%s/%s styling changed the layout or was missing\nplain: %q\nstripped: %q", server, tabNames[i], plain, ansi.Strip(colored))
			}
			verifyMenuContains(t, plain, state)
			if m.tab == agentsTab && server == "running" {
				verifyMenuContains(t, plain, "Needs you")
			}
		}
	}
}
