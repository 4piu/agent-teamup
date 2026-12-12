//go:build linux && acceptance

package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestTerminalMenuJourney(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Fatalf("terminal menu acceptance requires tmux: %v", err)
	}
	h := newConformanceHarness(t)
	h.env = replaceEnvironment(h.env, "TERM=xterm-256color", "TEAMUP_TEST_IDLE_TIMEOUT=5m", "DISPLAY=", "WAYLAND_DISPLAY=", "SSH_CONNECTION=", "NO_COLOR=")
	web := buildTerminalMenuBundle(t, h.root, "webui", []string{"plugin.schema.json"})
	t.Run("local terminal", func(t *testing.T) {
		manager := buildTerminalMenuBundle(t, h.root, "session-manager", []string{"plugin.schema.json", "templates.schema.json"})
		bin := filepath.Join(h.root, "apps")
		codexHome := filepath.Join(h.root, "codex-home")
		for _, dir := range []string{bin, codexHome} {
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		// The session manager uses the Unix WebSocket App Server transport.
		// The wrapper bridges it to the deterministic stdio fixture.
		buildBinary(t, "fixture-codex-app-server", filepath.Join(bin, "fixture-codex-app-server"), ".")
		buildBinary(t, "..", filepath.Join(bin, "codex"), "-tags", "acceptance", "./acceptance/followup/fake-codex-app")
		local := *h
		local.env = replaceEnvironment(h.env, "CODEX_HOME="+codexHome, "PATH="+bin+":/usr/bin:/bin")
		for _, size := range []struct{ cols, rows int }{{120, 36}, {80, 24}} {
			t.Run(fmt.Sprintf("%dx%d", size.cols, size.rows), func(t *testing.T) {
				runLocalMenuJourney(t, &local, web, manager, size.cols, size.rows)
			})
		}
	})
	t.Run("update restarts the room", func(t *testing.T) {
		testMenuUpdate(t, h)
	})
	t.Run("apply hand-edited settings", func(t *testing.T) {
		testMenuAppliesHandEditedSettings(t, h)
	})
	t.Run("room can idle with menu open", func(t *testing.T) {
		testMenuLeavesRoomIdle(t, h)
	})
	t.Run("localhost SSH", func(t *testing.T) {
		project := h.project(t, "remote-menu")
		h.installBundle(t, project, web)
		run := webProjectCommand(h, project, 20*time.Second)
		t.Cleanup(func() { _, _ = run("web", "stop") })
		menuCommand(t, run, "web", "start")
		address, code := currentMenuWebServer(t, run)
		command := privateSSHCommand(t, h, project, true)
		menu := newMenuTerminal(t, h.root, 120, 36)
		// SSH without a remote tty leaves its local terminal in canonical
		// mode. Use raw input so the menu receives single keystrokes.
		ssh := append([]string{"sh", "-c", `stty raw -echo && exec "$@"`, "sh"}, command.Args...)
		menu.open(".", command.Env, ssh...)
		screen := menu.wait("[Room]", "Web page server", "Address", address, "Pairing code", code)
		if strings.Contains(screen, "Open in browser") {
			t.Fatalf("SSH menu shows a browser opener without a display:\n%s", screen)
		}
		menu.quit()
		afterAddress, afterCode := currentMenuWebServer(t, run)
		if afterAddress != address || afterCode != code {
			t.Fatalf("SSH quit changed web address or code: %q %q, wanted %q %q", afterAddress, afterCode, address, code)
		}
	})
}

func testMenuAppliesHandEditedSettings(t *testing.T, h *conformanceHarness) {
	t.Helper()
	project := h.project(t, "hand-edited")
	run := webProjectCommand(h, project, 20*time.Second)
	menuCommand(t, run, "config", "set", "display_name", "Original room")
	menuCommand(t, run, "start")

	path := filepath.Join(project, ".teamup", "config", "settings.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	settings["display_name"] = json.RawMessage(`"Hand-edited room"`)
	writeSettings := func() {
		t.Helper()
		raw, err := json.MarshalIndent(settings, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	previousIdleTimeout, hadIdleTimeout := settings["idle_timeout_ms"]
	settings["idle_timeout_ms"] = json.RawMessage("1")
	writeSettings()

	menu := newMenuTerminal(t, h.root, 120, 36)
	menu.open(project, h.env, h.manager)
	menu.wait("[Room]")
	menu.keys("Right", "Right")
	menu.wait("[Settings]", "Edited by hand", "[Apply]")
	menu.selectRow("Room name", "Original room")
	menu.wait("Apply the edited files first.")
	menu.selectRow("Edited by hand", "[Apply]")
	menu.keys("Enter")
	const problem = "settings.json: idle_timeout_ms: must be between 10000 and 86400000"
	menu.wait("Couldn't apply the edited settings:", "d details")
	menu.waitForScreen(12*time.Second, "the reload problem on a row under Apply", func(screen string) bool {
		lines := strings.Split(strings.TrimSuffix(screen, "\n"), "\n")
		for _, line := range lines[:len(lines)-1] {
			row, _, _ := strings.Cut(line, "│")
			if strings.TrimSpace(strings.TrimLeft(row, " ▸")) == problem {
				return true
			}
		}
		return false
	})
	menu.keys("d")
	menu.wait("Nothing applied.", problem, "Esc back")
	menu.keys("Escape")
	menu.selectRow("Room name", "Original room")
	menu.assertSetting(run, "display_name", "Original room")

	if hadIdleTimeout {
		settings["idle_timeout_ms"] = previousIdleTimeout
	} else {
		delete(settings, "idle_timeout_ms")
	}
	writeSettings()
	menu.selectRow("Edited by hand", "[Apply]")
	menu.keys("Enter")
	menu.wait("Applied the edited settings.")
	menu.selectRow("Room name", "Hand-edited room")
	menu.waitForScreen(12*time.Second, "the applied value with the reload problem cleared", func(screen string) bool {
		return strings.Contains(screen, "Hand-edited room") && !strings.Contains(screen, problem) &&
			!strings.Contains(screen, "Edited by hand")
	})
	menu.assertSetting(run, "display_name", "Hand-edited room")
	menu.quit()
}

func buildTerminalMenuBundle(t *testing.T, root, name string, schemas []string) string {
	t.Helper()
	source := filepath.Join("..", "plugins", name)
	target := filepath.Join(root, name)
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	binary := "teamup-" + name
	buildBinary(t, source, filepath.Join(target, binary), "./cmd/"+binary)
	for _, name := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
		installRootlessArtifact(t, filepath.Join(source, name), filepath.Join(target, name), 0o600)
	}
	// Every plugin ships its packaged defaults beside its schemas.
	if err := os.Mkdir(filepath.Join(target, "config-defaults"), 0o700); err != nil {
		t.Fatal(err)
	}
	installRootlessArtifact(t, filepath.Join(source, "config-defaults", "settings.json"), filepath.Join(target, "config-defaults", "settings.json"), 0o600)
	// A bundle may also ship built-in templates beside its default settings.
	if _, err := os.Stat(filepath.Join(source, "config-defaults", "templates.json")); err == nil {
		installRootlessArtifact(t, filepath.Join(source, "config-defaults", "templates.json"), filepath.Join(target, "config-defaults", "templates.json"), 0o600)
	}
	if len(schemas) > 0 {
		if err := os.Mkdir(filepath.Join(target, "schemas"), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range schemas {
			installRootlessArtifact(t, filepath.Join(source, "schemas", name), filepath.Join(target, "schemas", name), 0o600)
		}
	}
	return filepath.Join(target, "manifest.json")
}

func runLocalMenuJourney(t *testing.T, h *conformanceHarness, web, manager string, columns, rows int) {
	t.Helper()
	project := h.project(t, fmt.Sprintf("menu-%d", columns))
	h.installBundle(t, project, web)
	h.installBundle(t, project, manager)
	templates := `{"menu-codex":{"adapter":"codex-app-server","model":"fixture-model","sandbox":"read-only","approval_policy":"never"}}`
	if err := os.WriteFile(filepath.Join(project, ".teamup", "config", "templates.json"), []byte(templates), 0o600); err != nil {
		t.Fatal(err)
	}
	run := webProjectCommand(h, project, 30*time.Second)
	t.Cleanup(func() { _, _ = run("web", "stop") })

	menu := newMenuTerminal(t, h.root, columns, rows)
	open := func() {
		menu.open(project, h.env, h.manager)
		menu.wait("[Room]", "Web page server", "Pairing code")
	}
	// Start with a known stopped room and avoid depending on whether installation
	// brought it up as a side effect.
	menuCommand(t, run, "config", "set", "on_demand", "true")
	menuCommand(t, run, "start")
	enabled := menuCommand(t, run, "plugin", "enable", "teamup.session-manager", "--json")
	serviceID := serviceIDFromEnablement(t, enabled)
	menuCommand(t, run, "stop")
	open()
	t.Log("starting and stopping the room from its Room row")
	menu.selectRow("Room", "[Start]")
	menu.keys("Enter")
	menu.wait("Room started.")
	menu.selectRow("Room", "[Stop]")
	menu.keys("Enter")
	menu.wait("Room stopped.")

	t.Log("starting the web server, reopening the menu, and stopping the web server")
	menu.selectRow("Web page server", "[Start]")
	menu.keys("Enter")
	menu.wait("Web page server started.")
	address, code := currentMenuWebServer(t, run)
	menu.wait(address, code, "Open in browser")
	menu.capture("room")
	menu.quit()
	open()
	menu.wait(address, code)
	menu.selectRow("Web page server", "[Stop]")
	menu.keys("Enter")
	menu.wait("Web page server stopped.")
	expectWebCommand(t, run, "Web page server: stopped\n", false, "web", "status")

	// Starting the web server also ensures the room. Stopping the web
	// server leaves that room running for the agent journey.
	room := decodeObject(t, menuCommand(t, run, "status", "--json"))
	if room["state"] != "running" {
		t.Fatalf("expected the room to remain running after web stop: %#v", room)
	}
	api := h.api(t, project)
	waitServiceAvailabilityWithin(t, api, api.operator(), serviceID, "ready", 60*time.Second)

	menu.keys("Right")
	menu.wait("[Agents]", "+ Add an agent")
	menu.selectRow("+ Add an agent", "")
	menu.keys("Enter")
	menu.wait("App", "Codex")
	menu.selectRow("Codex", "")
	menu.capture("add-agent")
	menu.keys("Enter")
	menu.wait("Model", "fixture-model")
	menu.selectRow("fixture-model", "")
	menu.keys("Enter")
	menu.wait("Reasoning effort", "medium")
	// Codex reports no adapter default, so the picker should already have
	// the fixture model's first effort selected.
	selectedEffort := regexp.MustCompile(`(?m)^│[ \t]+▸[ \t]+low(?:[ \t]+●)?[ \t]+│`)
	menu.waitForScreen(12*time.Second, "low selected in the Reasoning effort picker", selectedEffort.MatchString)
	menu.keys("Enter")
	menu.wait("Name", "Codex agent")
	menu.replaceInput("Menu Worker")
	menu.keys("Enter")
	menu.wait("[Create]")
	menu.keys("Enter")
	menu.wait("Creating Menu Worker…")
	menu.selectRow("Menu Worker", "")
	menu.capture("agents")
	menu.keys("Enter")
	menu.wait("Menu Worker", "Messages", "Remove from room")
	menu.capture("agent")
	menu.selectRow("Messages", "On")
	menu.keys("Enter")
	menu.wait("Messages to Menu Worker paused.")
	menu.selectRow("Messages", "Paused")
	menu.keys("Enter")
	menu.wait("Messages to Menu Worker resumed.")
	menu.selectRow("Remove from room", "")
	menu.keys("Enter")
	menu.wait("Keep its conversation", "Archive its conversation", "Delete its conversation")
	menu.selectRow("Keep its conversation", "")
	menu.keys("Enter")
	menu.wait("Remove Menu Worker from the room?", "[No]", "[Yes]")
	menu.capture("confirm")
	menu.keys("Right", "Enter")
	menu.wait("Removed Menu Worker.")
	menu.assertAgentRemoved(run, "Menu Worker")

	menu.keys("Right")
	menu.wait("[Settings]", "Room name")
	menu.capture("settings")
	menu.editSettings(run)

	menu.keys("Right")
	menu.wait("[Plugins]", "Agent manager")
	menu.capture("plugins")
	// A plugin's page holds its state and its actions.
	menu.selectRow("Agent manager", "Enabled · Running")
	menu.keys("Enter")
	menu.wait("State", "Enabled", "[Disable]")
	menu.capture("plugin-page")
	menu.selectRow("Enabled", "[Disable]")
	menu.keys("Enter")
	menu.wait("Disable the Agent manager? Its agents stop until you enable it again.", "[No]", "[Yes]")
	menu.keys("Right", "Enter")
	menu.wait("Agent manager disabled.")
	menu.selectRow("Enabled", "[Enable]")
	menu.keys("Enter")
	menu.wait("Agent manager enabled.")
	menu.keys("Escape")
	menu.wait("[Plugins]", "Agent manager")
	menu.selectRow("Agent manager", "Enabled · Running")

	menu.keys("Right")
	menu.wait("[Help]", "Save a diagnostics report")
	menu.capture("help")
	menu.selectRow("Save a diagnostics report", "")
	menu.keys("Enter")
	menu.wait("Saved a diagnostics report to")
	assertMenuDiagnostics(t, project)

	for _, tab := range []string{"[Plugins]", "[Settings]", "[Agents]", "[Room]"} {
		menu.keys("Left")
		menu.wait(tab)
	}
	menu.forceFailedSave(project, run)
	menu.quit()
}

func menuCommand(t *testing.T, run func(...string) ([]byte, error), arguments ...string) []byte {
	t.Helper()
	output, err := run(arguments...)
	if err != nil {
		t.Fatalf("teamup %v: %v\n%s", arguments, err, output)
	}
	return output
}

func currentMenuWebServer(t *testing.T, run func(...string) ([]byte, error)) (address, code string) {
	t.Helper()
	var status webServerFile
	var state struct {
		State string `json:"state"`
		*webServerFile
	}
	state.webServerFile = &status
	raw := menuCommand(t, run, "web", "status", "--json")
	if err := json.Unmarshal(raw, &state); err != nil || state.State != "running" || status.Address == "" ||
		!regexp.MustCompile("^"+webServerCode+"$").MatchString(status.Pairing.Code) {
		t.Fatalf("expected running server with a pairing code: %s (%v)", raw, err)
	}
	return status.Address, status.Pairing.Code
}

func assertMenuDiagnostics(t *testing.T, project string) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(project, "teamup-report-*.txt"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("diagnostics report paths: %v (%v)", paths, err)
	}
	name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(paths[0]), "teamup-report-"), ".txt")
	if _, err := time.ParseInLocation("20060102-150405", name, time.Local); err != nil {
		t.Fatalf("diagnostics report timestamp: %v", err)
	}
	info, err := os.Stat(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() == 0 {
		t.Fatalf("diagnostics report has mode %v and size %d", info.Mode(), info.Size())
	}
}

type menuTerminal struct {
	t             *testing.T
	socket        string
	columns, rows int
}

func newMenuTerminal(t *testing.T, root string, columns, rows int) *menuTerminal {
	t.Helper()
	dir, err := os.MkdirTemp(root, "menu-pty-")
	if err != nil {
		t.Fatal(err)
	}
	menu := &menuTerminal{t: t, socket: filepath.Join(dir, "tmux"), columns: columns, rows: rows}
	t.Cleanup(func() {
		if _, err := menu.tmux("send-keys", "Escape", "Escape", "Escape", "q"); err == nil {
			for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
				if _, err := menu.tmux("has-session"); err != nil {
					return
				}
			}
		}
		_, _ = menu.tmux("kill-server")
	})
	return menu
}

func (menu *menuTerminal) tmux(arguments ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	arguments = append([]string{"-S", menu.socket, "-f", "/dev/null"}, arguments...)
	output, err := exec.CommandContext(ctx, "tmux", arguments...).CombinedOutput()
	return string(output), err
}

func (menu *menuTerminal) open(project string, environment []string, arguments ...string) {
	menu.t.Helper()
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	command := "cd " + quote(project) + " && exec env -i"
	for _, name := range []string{"HOME", "PATH", "TERM", "TMPDIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME",
		"XDG_RUNTIME_DIR", "XDG_STATE_HOME", "CODEX_HOME", "DISPLAY", "WAYLAND_DISPLAY",
		"SSL_CERT_FILE", "TEAMUP_RELEASE_API_BASE", "TEAMUP_ENABLE_TEST_COMMANDS", "TEAMUP_TEST_IDLE_TIMEOUT", "TEAMUP_TEST_EFFECT_DRAIN", "TEAMUP_TEST_SHUTDOWN_BUDGET"} {
		command += " " + quote(name+"="+environmentValue(environment, name))
	}
	for _, arg := range arguments {
		command += " " + quote(arg)
	}
	if output, err := menu.tmux("new-session", "-d", "-x", strconv.Itoa(menu.columns), "-y", strconv.Itoa(menu.rows),
		"sleep 60", ";", "set-option", "status", "off", ";", "set-window-option", "remain-on-exit", "failed",
		";", "respawn-pane", "-k", command); err != nil {
		menu.t.Fatalf("open terminal menu: %v\n%s", err, output)
	}
	wantSize := fmt.Sprintf("%dx%d", menu.columns, menu.rows)
	screenSize, err := menu.tmux("display-message", "-p", "#{pane_width}x#{pane_height}")
	if err != nil || strings.TrimSpace(screenSize) != wantSize {
		menu.t.Fatalf("terminal size %q, want %s: %v", screenSize, wantSize, err)
	}
}

func (menu *menuTerminal) keys(keys ...string) {
	menu.t.Helper()
	if output, err := menu.tmux(append([]string{"send-keys"}, keys...)...); err != nil {
		menu.t.Fatalf("send terminal keys %q: %v\n%s", keys, err, output)
	}
}

func (menu *menuTerminal) replaceInput(text string) {
	menu.t.Helper()
	menu.keys("End", "C-u")
	menu.keys("-l", text)
}

func (menu *menuTerminal) screen() string {
	menu.t.Helper()
	screen, err := menu.tmux("capture-pane", "-p")
	if err != nil {
		menu.t.Fatalf("read terminal menu screen: %v\n%s", err, screen)
	}
	return screen
}

func (menu *menuTerminal) wait(words ...string) string {
	menu.t.Helper()
	description := fmt.Sprintf("%q", words)
	return menu.waitForScreen(12*time.Second, description, func(screen string) bool {
		text := strings.Join(strings.Fields(strings.ReplaceAll(screen, "│", " ")), " ")
		for _, word := range words {
			if !strings.Contains(text, word) {
				return false
			}
		}
		return true
	})
}

func (menu *menuTerminal) waitForScreen(timeout time.Duration, description string, matches func(string) bool) string {
	menu.t.Helper()
	var screen string
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		screen = menu.screen()
		if matches(screen) {
			return screen
		}
	}
	menu.t.Fatalf("terminal menu never showed %s:\n%s", description, screen)
	return ""
}

func (menu *menuTerminal) selectRow(label, value string) {
	menu.t.Helper()
	menu.moveToRow(label, value, false)
}

func (menu *menuTerminal) moveToRow(label, value string, heading bool) {
	menu.t.Helper()
	matches := func(screen string) bool {
		for _, line := range strings.Split(screen, "\n") {
			row, _, _ := strings.Cut(strings.TrimPrefix(line, "│"), "│")
			row = strings.TrimSpace(row)
			if !strings.HasPrefix(row, "▸") {
				continue
			}
			row = strings.TrimSpace(strings.TrimPrefix(row, "▸"))
			if heading && !strings.HasPrefix(row, "▸ ") && !strings.HasPrefix(row, "▾ ") {
				continue
			}
			row = strings.TrimLeft(row, " ▸▾")
			if (row == label || strings.HasPrefix(row, label+"  ") || strings.HasPrefix(row, label+" ▸")) && strings.Contains(row, value) {
				return true
			}
		}
		return false
	}
	for _, key := range []string{"Down", "Up"} {
		for range 35 {
			before := menu.screen()
			if matches(before) {
				return
			}
			menu.keys(key)
			for deadline := time.Now().Add(180 * time.Millisecond); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if menu.screen() != before {
					break
				}
			}
		}
	}
	menu.t.Fatalf("could not select row %q with value %q:\n%s", label, value, menu.screen())
}

func (menu *menuTerminal) capture(name string) {
	menu.t.Helper()
	dir := os.Getenv("TEAMUP_MENU_CAPTURES")
	if dir == "" {
		return
	}
	screen, err := menu.tmux("capture-pane", "-p", "-e", "-N")
	if err != nil {
		menu.t.Fatalf("capture %s: %v\n%s", name, err, screen)
	}
	filename := fmt.Sprintf("%s-%dx%d.ansi", name, menu.columns, menu.rows)
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(screen), 0o600); err != nil {
		menu.t.Fatal(err)
	}
}

func (menu *menuTerminal) quit() {
	menu.t.Helper()
	menu.keys("q")
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, err := menu.tmux("has-session"); err != nil {
			return
		}
	}
	pane, _ := menu.tmux("display-message", "-p", "#{pane_dead} #{pane_dead_status} #{pane_current_command}")
	menu.t.Fatalf("terminal menu did not exit after q (dead, exit status, command: %s):\n%s", strings.TrimSpace(pane), menu.screen())
}

func (menu *menuTerminal) editSettings(run func(...string) ([]byte, error)) {
	menu.t.Helper()
	for _, group := range []struct {
		label string
		edits []menuSettingEdit
	}{
		{"Room", []menuSettingEdit{
			{label: "Room name", key: "display_name", input: "Menu journey", saved: "Menu journey"},
			{label: "Stop the room after", key: "idle_timeout_ms", input: "12 minutes", saved: float64(720000)},
			{label: "Allow rejoin", key: "allow_dismissed_rejoin", saved: true},
		}},
		{"Messages", []menuSettingEdit{
			{label: "Excerpt length", key: "excerpt_bytes", input: "1 KB", saved: float64(1024)},
			{label: "Messages per delivery", key: "land_message_count", input: "7", saved: float64(7)},
		}},
		{"Delivery", []menuSettingEdit{
			{label: "After a usage limit resets", key: "limit_resume", choice: "Wait until I start it", saved: "never"},
		}},
		{"Usage", []menuSettingEdit{
			{label: "Warn at", key: "usage_warn_percent", input: "83", saved: float64(83)},
		}},
		{"Advanced", []menuSettingEdit{
			{label: "Plugin change rate", key: "service_change_rate_per_s", input: "31", saved: float64(31)},
		}},
	} {
		if group.label != "Room" {
			menu.moveToRow(group.label, "", true)
			menu.keys("Enter")
		}
		for _, edit := range group.edits {
			menu.selectRow(edit.label, "")
			menu.keys("Enter")
			switch {
			case edit.input != "":
				menu.wait("Enter save", "Esc cancel")
				menu.replaceInput(edit.input)
				menu.keys("Enter")
			case edit.choice != "":
				menu.wait("Enter choose", "Esc cancel", edit.choice)
				menu.selectRow(edit.choice, "")
				menu.keys("Enter")
			}
			menu.wait("Saved.")
			menu.assertSetting(run, edit.key, edit.saved)
		}
	}
}

type menuSettingEdit struct {
	label, key, input, choice string
	saved                     any
}

func (menu *menuTerminal) assertSetting(run func(...string) ([]byte, error), key string, want any) {
	menu.t.Helper()
	var response struct {
		Configuration struct {
			Entries []struct {
				Key   string `json:"key"`
				Saved any    `json:"saved"`
			} `json:"entries"`
		} `json:"configuration"`
	}
	raw := menuCommand(menu.t, run, "config", "show", "--json")
	if err := json.Unmarshal(raw, &response); err != nil {
		menu.t.Fatalf("read config show JSON: %v\n%s", err, raw)
	}
	for _, entry := range response.Configuration.Entries {
		if entry.Key == key {
			if entry.Saved != want {
				menu.t.Fatalf("setting %s saved %#v, want %#v", key, entry.Saved, want)
			}
			return
		}
	}
	menu.t.Fatalf("config show did not include %s", key)
}

func (menu *menuTerminal) assertAgentRemoved(run func(...string) ([]byte, error), name string) {
	menu.t.Helper()
	if raw := menuCommand(menu.t, run, "agent", "list", "--json"); strings.Contains(string(raw), strconv.Quote(name)) {
		menu.t.Fatalf("removed agent remains in agent list: %s", raw)
	}
}

func (menu *menuTerminal) forceFailedSave(project string, run func(...string) ([]byte, error)) {
	menu.t.Helper()
	dir := filepath.Join(project, ".teamup", "config")
	info, err := os.Stat(dir)
	if err != nil {
		menu.t.Fatal(err)
	}
	// A read-only settings directory lets the editor accept the text but makes
	// the real config command fail to persist it.
	menu.t.Cleanup(func() { _ = os.Chmod(dir, info.Mode().Perm()) })
	if err := os.Chmod(dir, 0o500); err != nil {
		menu.t.Fatal(err)
	}
	output, err := run("config", "set", "display_name", "Rejected room name")
	if err == nil {
		menu.t.Fatalf("read-only settings fixture unexpectedly saved: %s", output)
	}
	stderr := strings.TrimSuffix(string(output), "\n")
	lines := strings.Split(stderr, "\n")
	reason := strings.TrimSpace(strings.TrimPrefix(lines[len(lines)-1], "teamup:"))
	if reason == "" {
		menu.t.Fatalf("config command did not give a Teamup refusal: %s", output)
	}
	menu.selectRow("Room name", "")
	menu.keys("Enter")
	menu.wait("Enter save", "Esc cancel")
	menu.replaceInput("Rejected room name")
	menu.keys("Enter")
	reasonStart := strings.Fields(reason)[0]
	menu.wait("Couldn't save Room name: "+reasonStart, "d details")
	menu.capture("failure")
	menu.keys("d")
	// Predict only the terminal wrapping of each original stderr line. Compare
	// the resulting rows exactly so spaces within a row and original line
	// breaks are still checked. tmux omits right-edge padding.
	var wantDetails []string
	for _, line := range lines {
		wrapped := ansi.Hardwrap(ansi.Wordwrap(line, menu.columns, ""), menu.columns, true)
		for _, row := range strings.Split(wrapped, "\n") {
			wantDetails = append(wantDetails, strings.TrimRight(row, " "))
		}
	}
	menu.waitForScreen(12*time.Second, "the complete CLI failure in the details body", func(screen string) bool {
		frame := strings.Split(strings.TrimSuffix(screen, "\n"), "\n")
		if len(frame) < 7 || !strings.Contains(frame[len(frame)-1], "Esc back") {
			return false
		}
		body := frame[4 : len(frame)-2]
		return len(body) >= len(wantDetails) && slices.Equal(body[:len(wantDetails)], wantDetails) &&
			!slices.ContainsFunc(body[len(wantDetails):], func(row string) bool { return row != "" })
	})
	if err := os.Chmod(dir, info.Mode().Perm()); err != nil {
		menu.t.Fatalf("restore settings directory mode: %v", err)
	}
	menu.keys("Escape")
	menu.wait("[Room]", "Room name")
	menu.assertSetting(run, "display_name", "Menu journey")
}
