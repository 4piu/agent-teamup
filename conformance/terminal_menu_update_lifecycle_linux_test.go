//go:build linux && acceptance

package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

// menuUpdateRoom is a scratch project whose room runs core 0.1.0 while the
// installed teamup command is 0.1.1, the state the Help tab's update row
// exists for. The fake release source offers both versions.
type menuUpdateRoom struct {
	local    conformanceHarness
	launcher string
	project  string
	run      func(...string) ([]byte, error)
	// runOld is the 0.1.0 command that started the room. A room starts on
	// the version of the command that starts it, so the older command is
	// what leaves it behind the installed one.
	runOld func(...string) ([]byte, error)
}

// newMenuUpdateRoom builds the scratch project. With the installed command at
// 0.1.1 the room is behind it (the opening menu cannot move a running room);
// with the command at 0.1.0 the room matches it and a newer release exists.
func newMenuUpdateRoom(t *testing.T, name string, installedCommand string, withWebPage bool) *menuUpdateRoom {
	t.Helper()
	const old, current = "0.1.0", "0.1.1"
	h := newConformanceHarness(t)
	h.env = replaceEnvironment(h.env, "TERM=xterm-256color", "TEAMUP_TEST_IDLE_TIMEOUT=5m", "DISPLAY=", "WAYLAND_DISPLAY=", "SSH_CONNECTION=", "NO_COLOR=")
	source, certificate := serveMenuCoreReleases(t, old, current)
	h.env = replaceEnvironment(h.env, "SSL_CERT_FILE="+certificate, "TEAMUP_RELEASE_API_BASE="+source)
	home := ""
	for _, entry := range h.env {
		if value, ok := strings.CutPrefix(entry, "HOME="); ok {
			home = value
		}
	}
	room := &menuUpdateRoom{local: *h, launcher: filepath.Join(home, ".local", "bin", "teamup")}
	if err := os.MkdirAll(filepath.Dir(room.launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, "..", room.launcher, "-ldflags", menuReleaseFlags(installedCommand), "./cmd/teamup")
	room.project = room.local.project(t, name)
	runWith := func(executable string) func(...string) ([]byte, error) {
		return func(args ...string) ([]byte, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, executable, args...)
			command.Dir, command.Env = room.project, room.local.env
			return command.CombinedOutput()
		}
	}
	older := filepath.Join(home, "teamup-0.1.0")
	buildBinary(t, "..", older, "-ldflags", menuReleaseFlags(old), "./cmd/teamup")
	room.run, room.runOld = runWith(room.launcher), runWith(older)
	if withWebPage {
		web := buildTerminalMenuBundle(t, h.root, "webui", []string{"plugin.schema.json"})
		room.local.installBundle(t, room.project, web)
	}
	menuCommand(t, room.runOld, "install", "core@"+old)
	t.Cleanup(func() { _, _ = room.run("web", "stop"); _, _ = room.run("stop") })
	return room
}

func (room *menuUpdateRoom) status(t *testing.T) map[string]any {
	t.Helper()
	return decodeObject(t, menuCommand(t, room.run, "status", "--json"))
}

func (room *menuUpdateRoom) starts(t *testing.T) int {
	t.Helper()
	count := 0
	_ = filepath.Walk(filepath.Join(room.project, ".teamup"), func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() && info.Name() == "server.log" {
			data, _ := os.ReadFile(path)
			count += strings.Count(string(data), " starting at ")
		}
		return nil
	})
	return count
}

// helpUpdate opens the menu on its Help tab and selects the update row.
func (room *menuUpdateRoom) helpUpdate(t *testing.T, value string) *menuTerminal {
	t.Helper()
	menu := newMenuTerminal(t, room.local.root, 120, 36)
	menu.open(room.project, room.local.env, room.launcher)
	menu.wait("[Room]")
	for _, tab := range []string{"[Agents]", "[Settings]", "[Plugins]", "[Help]"} {
		menu.keys("Right")
		menu.wait(tab)
	}
	menu.selectRow("Update to 0.1.1", value)
	return menu
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// pageServerReads pairs a browser with the page server at address and reads
// what its Diagnostics page renders from: the plugin list and the page itself.
// webStatus requires `web status --json` to report a running page server and
// adds the process and start time, which only the server's own record holds.
func (room *menuUpdateRoom) webStatus(t *testing.T) (webServerFile, error) {
	t.Helper()
	var state struct {
		State string `json:"state"`
		webServerFile
	}
	output, err := room.run("web", "status", "--json")
	if err != nil {
		return webServerFile{}, fmt.Errorf("web status --json: %w: %s", err, output)
	}
	if err := json.Unmarshal(output, &state); err != nil || state.State != "running" {
		return webServerFile{}, fmt.Errorf("page server not running: %s (%v)", output, err)
	}
	record, err := loadWebServerFile(room.project)
	if err != nil || record.Listen != state.Listen || record.Address != state.Address {
		return webServerFile{}, fmt.Errorf("the server's record disagrees with its status %s: %#v (%v)", output, record, err)
	}
	return record, nil
}

func startedLater(after, before webServerFile) bool {
	a, errA := time.Parse(time.RFC3339, after.StartedAt)
	b, errB := time.Parse(time.RFC3339, before.StartedAt)
	return errA == nil && errB == nil && a.After(b)
}

func pageServerReads(t *testing.T, room *menuUpdateRoom) (plugins, page []byte) {
	t.Helper()
	address, code := currentMenuWebServer(t, room.run)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	origin := strings.TrimSuffix(address, "/")
	payload, _ := json.Marshal(map[string]string{"name": "Update acceptance browser", "code": code})
	response := webUIRequest(t, client, http.MethodPost, origin+"/pair", "", payload, map[string]string{"Origin": origin, "Content-Type": "application/json"})
	body := readWebUIBody(t, response)
	var pair struct {
		Path string `json:"authenticated_path"`
	}
	if response.StatusCode != http.StatusOK || json.Unmarshal(body, &pair) != nil || !strings.HasPrefix(pair.Path, "/c/") {
		t.Fatalf("pairing with the page server: HTTP %d, %s", response.StatusCode, body)
	}
	base := origin + strings.TrimSuffix(pair.Path, "/")
	activateWebUIBrowser(t, client, base, origin)
	read := func(path string) []byte {
		response := webUIRequest(t, client, http.MethodGet, base+path, "", nil, nil)
		body := readWebUIBody(t, response)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: HTTP %d, %s", path, response.StatusCode, body)
		}
		return body
	}
	plugins, page = read("/api/v1/plugins"+webUIBrowserQuery), read("/")
	references := regexp.MustCompile(`(?:src|href)="\./([^"]+)"`).FindAllSubmatch(page, -1)
	if len(references) == 0 {
		t.Fatalf("the page references no assets: %s", page)
	}
	fetched := map[string]bool{}
	for _, reference := range references {
		if len(read("/"+string(reference[1]))) == 0 {
			t.Fatalf("the page server served an empty %s", reference[1])
		}
		fetched[string(reference[1])] = true
	}
	for _, required := range []string{"app.js", "app.css"} {
		if !fetched[required] {
			t.Fatalf("the page does not reference its %s (references: %v)", required, fetched)
		}
	}
	return plugins, page
}

// assertPageServesInstalled reads what the page's Diagnostics renders from
// the running page server: its selected Web UI version equals the installed
// one, and the page it serves references assets that load.
func (room *menuUpdateRoom) assertPageServesInstalled(t *testing.T) {
	t.Helper()
	plugins, page := pageServerReads(t, room)
	selected := func(raw []byte) string {
		var list struct {
			Plugins []struct {
				ID      string `json:"plugin_id"`
				Version string `json:"observed_version"`
			} `json:"plugins"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			t.Fatalf("plugin list: %v: %s", err, raw)
		}
		for _, plugin := range list.Plugins {
			if plugin.ID == "teamup.webui" {
				return plugin.Version
			}
		}
		t.Fatalf("no teamup.webui in %s", raw)
		return ""
	}
	installed := selected(menuCommand(t, room.run, "plugin", "status", "--json"))
	if shown := selected(plugins); shown == "" || shown != installed {
		t.Fatalf("the page shows Web UI %q, the installed one is %q", shown, installed)
	}
	if len(page) == 0 {
		t.Fatal("the page server served no page")
	}
}

func TestTerminalMenuUpdateLifecycle(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Fatalf("terminal menu acceptance requires tmux: %v", err)
	}
	pinned := func(t *testing.T, room *menuUpdateRoom, want string) {
		t.Helper()
		doc, err := toolchain.Read(room.project)
		if err != nil || doc.Core.Version != want {
			t.Fatalf("core pin = %q, want %q (%v)", doc.Core.Version, want, err)
		}
	}

	const behind, available = "this room runs 0.1.0", "0.1.1 available"
	t.Run("room behind the command is updated and restarted", func(t *testing.T) {
		room := newMenuUpdateRoom(t, "menu-behind", "0.1.1", false)
		menuCommand(t, room.runOld, "start")
		before := room.status(t)
		if release, _ := before["release"].(map[string]any); release == nil || fmt.Sprint(release["installed"]) != "0.1.0" {
			t.Fatalf("before the update the room should report running 0.1.0 under a 0.1.1 command: %#v", before)
		}
		starts := room.starts(t)
		menu := room.helpUpdate(t, behind)
		menu.wait("Version", "(stable) · this room runs 0.1.0")
		menu.keys("Enter")
		menu.wait("Update "+filepath.Base(room.project)+" to 0.1.1? Its room stops while it updates, then starts again.", "[No]", "[Yes]")
		menu.keys("Right", "Enter")
		menu.wait("Updated to 0.1.1. Quit and reopen the menu to use the new version.")
		// The Help rows refresh after the action: one version on both sides,
		// and no update row left.
		menu.wait("0.1.1 (stable) · this room runs 0.1.1", "Check for updates")
		pinned(t, room, "0.1.1")
		after := room.status(t)
		if _, has := after["release"]; has || after["state"] != "running" || after["reachable"] != true || menuRoomPID(after) == menuRoomPID(before) {
			t.Fatalf("expected a restarted room on one version: before=%#v after=%#v", before, after)
		}
		if got := room.starts(t); got != starts+1 {
			t.Fatalf("server.log start lines = %d, want %d", got, starts+1)
		}
		menu.quit()
	})

	t.Run("room stopped is updated and not started", func(t *testing.T) {
		room := newMenuUpdateRoom(t, "menu-stopped", "0.1.0", false)
		menuCommand(t, room.run, "start")
		menuCommand(t, room.run, "stop")
		menu := room.helpUpdate(t, available)
		menu.keys("Enter")
		menu.wait("Update "+filepath.Base(room.project)+" to 0.1.1? Its room uses it when it next starts.", "[No]", "[Yes]")
		menu.keys("Right", "Enter")
		menu.wait("Updated to 0.1.1. The room uses it when it next starts.")
		pinned(t, room, "0.1.1")
		if after := room.status(t); after["state"] == "running" {
			t.Fatalf("a stopped room was started by the update: %#v", after)
		}
		menuCommand(t, room.run, "start")
		if after := room.status(t); fmt.Sprint(after["running_version"]) != "0.1.1" {
			t.Fatalf("the next start should run 0.1.1: %#v", after)
		}
		menu.quit()
	})

	t.Run("page server restarts on the same address", func(t *testing.T) {
		room := newMenuUpdateRoom(t, "menu-page", "0.1.1", true)
		listen := fmt.Sprintf("127.0.0.1:%d", freeLoopbackPort(t))
		menuCommand(t, room.runOld, "start")
		menuCommand(t, room.run, "web", "start", "--listen", listen)
		beforeWeb, err := room.webStatus(t)
		if err != nil || beforeWeb.Listen != listen {
			t.Fatalf("page server before the update: %#v (%v)", beforeWeb, err)
		}
		menu := room.helpUpdate(t, behind)
		menu.keys("Enter")
		menu.wait("Update "+filepath.Base(room.project)+" to 0.1.1? Its room stops while it updates, then starts again.", "[No]", "[Yes]")
		menu.keys("Right", "Enter")
		menu.wait("Updated to 0.1.1. Quit and reopen the menu to use the new version. Reload the web page to use it.")
		room.assertPageServesInstalled(t)
		afterWeb, err := room.webStatus(t)
		if err != nil || afterWeb.Listen != listen || afterWeb.PID == beforeWeb.PID || !startedLater(afterWeb, beforeWeb) {
			t.Fatalf("page server should restart on %s: before=%#v after=%#v (%v)", listen, beforeWeb, afterWeb, err)
		}
		if state := string(menuCommand(t, room.run, "web", "status", "--json")); !strings.Contains(state, `"running"`) {
			t.Fatalf("page server not running after the update: %s", state)
		}
		pinned(t, room, "0.1.1")
		menu.quit()
	})

	t.Run("page server started in the foreground comes back in the background", func(t *testing.T) {
		room := newMenuUpdateRoom(t, "menu-open", "0.1.1", true)
		menuCommand(t, room.runOld, "start")
		foreground := newMenuTerminal(t, room.local.root, 120, 36)
		foreground.open(room.project, room.local.env, "TEAMUP_WEBUI_NO_BROWSER=1", room.launcher, "open")
		var beforeWeb webServerFile
		deadline := time.Now().Add(15 * time.Second)
		for ; time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			record, err := room.webStatus(t)
			if err == nil {
				beforeWeb = record
				break
			}
		}
		if beforeWeb.Listen == "" {
			t.Fatalf("teamup open did not start a page server:\n%s", foreground.screen())
		}
		if _, err := foreground.tmux("has-session"); err != nil {
			t.Fatalf("the foreground page server is not running in its terminal: %v", err)
		}
		menu := room.helpUpdate(t, behind)
		menu.keys("Enter")
		menu.wait("Update "+filepath.Base(room.project)+" to 0.1.1? Its room stops while it updates, then starts again.", "[No]", "[Yes]")
		menu.keys("Right", "Enter")
		menu.wait("Updated to 0.1.1. Quit and reopen the menu to use the new version. Reload the web page to use it.")
		afterWeb, err := room.webStatus(t)
		if err != nil || afterWeb.Listen != beforeWeb.Listen || afterWeb.PID == beforeWeb.PID || !startedLater(afterWeb, beforeWeb) {
			t.Fatalf("page server should return on %s with a later start: before=%#v after=%#v (%v)", beforeWeb.Listen, beforeWeb, afterWeb, err)
		}
		// The foreground terminal ended with its server; the new one is not
		// attached to it.
		waitWebCondition(t, 10*time.Second, "the foreground page server's terminal to end", func() bool {
			_, err := foreground.tmux("has-session")
			return err != nil
		})
		if state := string(menuCommand(t, room.run, "web", "status", "--json")); !strings.Contains(state, `"running"`) {
			t.Fatalf("page server not running after the update: %s", state)
		}
		room.assertPageServesInstalled(t)
		menu.quit()
	})

	t.Run("room stopped from outside while Help is open", func(t *testing.T) {
		room := newMenuUpdateRoom(t, "menu-outside-stop", "0.1.1", false)
		menuCommand(t, room.runOld, "start")
		menu := room.helpUpdate(t, behind)
		menuCommand(t, room.run, "stop")
		starts := room.starts(t)
		menu.keys("Enter")
		menu.wait("Update "+filepath.Base(room.project)+" to 0.1.1? Its room uses it when it next starts.", "[No]", "[Yes]")
		menu.keys("Right", "Enter")
		menu.wait("Updated to 0.1.1. The room uses it when it next starts.")
		pinned(t, room, "0.1.1")
		if after := room.status(t); after["state"] == "running" || room.starts(t) != starts {
			t.Fatalf("the update restarted a room that had been stopped: %#v", after)
		}
		menu.quit()
	})

	t.Run("room started from outside after a stopped-room confirmation", func(t *testing.T) {
		room := newMenuUpdateRoom(t, "menu-outside-start", "0.1.0", false)
		menuCommand(t, room.run, "start")
		menuCommand(t, room.run, "stop")
		menu := room.helpUpdate(t, available)
		menu.keys("Enter")
		menu.wait("Its room uses it when it next starts.", "[No]", "[Yes]")
		menuCommand(t, room.run, "start")
		startedPID := menuRoomPID(room.status(t))
		menu.keys("Right", "Enter")
		// The line is cut at the terminal width; its details hold the rest.
		menu.wait("Couldn't update to 0.1.1: the room started after you opened the confirmation.")
		menu.keys("d")
		menu.wait("Choose the update again to confirm a restart.")
		pinned(t, room, "0.1.0")
		if after := room.status(t); after["state"] != "running" || menuRoomPID(after) != startedPID {
			t.Fatalf("the room should be left running as the same process %d: %#v", startedPID, after)
		}
		menu.quit()
	})
}
