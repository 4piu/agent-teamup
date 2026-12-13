//go:build linux && acceptance

package conformance

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// firstInstallRoom is a scratch room with a service plugin bundle ready to
// install with the public manager.
type firstInstallRoom struct {
	h        *conformanceHarness
	project  string
	manifest string
	// startedFile, when set, is the file the fixture service writes when it
	// starts, so a test can see a start whatever core reports it.
	startedFile string
}

func newFirstInstallRoom(t *testing.T) *firstInstallRoom {
	t.Helper()
	h := newConformanceHarness(t)
	dir := filepath.Join(h.root, "first-install-bundle")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, "fixture-plugin", filepath.Join(dir, "teamup-fixture-plugin"), ".")
	data, err := os.ReadFile(filepath.Join("fixture-plugin", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(manifest, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "THIRD_PARTY_NOTICES.txt"), []byte("Test fixture has no third-party dependencies.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &firstInstallRoom{h: h, project: h.project(t, "first-install-project"), manifest: manifest}
}

const fixtureServiceID = "fixture.service"

// prepare puts the fixture service's own configuration file in place, if it is
// not there, because the service reads it when it starts and an install can
// turn the plugin on.
func (r *firstInstallRoom) prepare(t *testing.T) {
	t.Helper()
	active := filepath.Join(r.project, ".teamup", "data", "plugins", fixtureServiceID)
	file := filepath.Join(active, "config.json")
	if _, err := os.Stat(file); err == nil {
		return
	}
	if err := os.MkdirAll(active, 0o700); err != nil {
		t.Fatal(err)
	}
	config := []byte("{}\n")
	if r.startedFile != "" {
		config, _ = json.Marshal(map[string]any{"started_file": r.startedFile})
	}
	if err := os.WriteFile(file, config, 0o600); err != nil {
		t.Fatal(err)
	}
}

// launch runs a command through the launcher, the `teamup` people type, which
// applies a pending turn-on before it hands the command to the project's core.
func (r *firstInstallRoom) launch(t *testing.T, arguments ...string) []byte {
	t.Helper()
	command := exec.Command(r.h.manager, arguments...)
	command.Dir, command.Env = r.project, r.h.env
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("teamup %v: %v\n%s", arguments, err, output)
	}
	return output
}

// install runs `teamup install` on the bundle and returns what it printed.
func (r *firstInstallRoom) install(t *testing.T, bundle string) string {
	t.Helper()
	r.prepare(t)
	command := exec.Command(r.h.manager, "install", bundle)
	command.Dir, command.Env = r.project, r.h.env
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("teamup install %s: %v\n%s", bundle, err, output)
	}
	return string(output)
}

func (r *firstInstallRoom) status(t *testing.T, id string) string {
	t.Helper()
	for _, line := range strings.Split(string(r.launch(t, "plugin", "status")), "\n") {
		if fields := strings.Split(line, "\t"); len(fields) >= 2 && fields[0] == id {
			return fields[1]
		}
	}
	t.Fatalf("plugin status has no line for %s", id)
	return ""
}

func (r *firstInstallRoom) waitStatus(t *testing.T, id, want string) {
	t.Helper()
	var got string
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if got = r.status(t, id); got == want {
			return
		}
	}
	t.Fatalf("%s never read %q; last %q", id, want, got)
}

func (r *firstInstallRoom) stopRoom(t *testing.T) {
	t.Helper()
	r.launch(t, "stop")
}

// A plugin installed for the first time into a running room is turned on and
// starts.
func TestFirstInstallTurnsPluginOnInRunningRoom(t *testing.T) {
	r := newFirstInstallRoom(t)
	r.launch(t, "start")
	output := r.install(t, filepath.Dir(r.manifest))
	if !strings.Contains(output, fixtureServiceID+" is on.") {
		t.Fatalf("install did not say the plugin is on:\n%s", output)
	}
	r.waitStatus(t, fixtureServiceID, "Enabled · Running")
}

// With the room stopped, the install says the plugin turns on at the next
// start, writes nothing into the room's data, and the start turns it on.
func TestFirstInstallInStoppedRoomTurnsOnAtNextStart(t *testing.T) {
	r := newFirstInstallRoom(t)
	r.stopRoom(t)
	r.prepare(t)
	before := snapshotFiles(t, filepath.Join(r.project, ".teamup", "data"))
	output := r.install(t, filepath.Dir(r.manifest))
	if !strings.Contains(output, "turns on when the room starts.") {
		t.Fatalf("install did not say when the plugin turns on:\n%s", output)
	}
	if after := snapshotFiles(t, filepath.Join(r.project, ".teamup", "data")); after != before {
		t.Fatalf("a stopped-room install changed the room's data:\nbefore=%s\nafter=%s", before, after)
	}
	pending := filepath.Join(r.project, ".teamup", "run", "pending-turn-on.json")
	if _, err := os.Stat(pending); err != nil {
		t.Fatalf("a stopped-room install left no pending turn-on record: %v", err)
	}
	r.launch(t, "start")
	r.waitStatus(t, fixtureServiceID, "Enabled · Running")
	// The entry is removed from the file; the file may stay, with no entry.
	if data, err := os.ReadFile(pending); err == nil && strings.Contains(string(data), fixtureServiceID) {
		t.Fatalf("the pending turn-on record outlived the start that applied it: %s", data)
	}
	// The turn-on is spent: turn it off, restart the room, it stays off.
	r.launch(t, "plugin", "disable", fixtureServiceID)
	r.stopRoom(t)
	r.launch(t, "start")
	if got := r.status(t, fixtureServiceID); got != "Disabled" {
		t.Fatalf("a spent turn-on came back at the next start: %q", got)
	}
}

// Installing again what is already installed leaves its enablement alone.
func TestReinstallKeepsPluginOff(t *testing.T) {
	r := newFirstInstallRoom(t)
	r.launch(t, "start")
	r.install(t, filepath.Dir(r.manifest))
	r.waitStatus(t, fixtureServiceID, "Enabled · Running")
	r.launch(t, "plugin", "disable", fixtureServiceID)
	output := r.install(t, filepath.Dir(r.manifest))
	if strings.Contains(output, " is on.") || strings.Contains(output, "turns on when") {
		t.Fatalf("a second install turned the plugin on:\n%s", output)
	}
	if got := r.status(t, fixtureServiceID); got != "Disabled" {
		t.Fatalf("a second install changed enablement: %q", got)
	}
	// The same with the room stopped: still off after the next start.
	r.stopRoom(t)
	r.install(t, filepath.Dir(r.manifest))
	r.launch(t, "start")
	if got := r.status(t, fixtureServiceID); got != "Disabled" {
		t.Fatalf("a second install in a stopped room turned the plugin on at start: %q", got)
	}
}

// After `plugin remove` the plugin is not installed any more, so installing it
// again turns it on.
func TestInstallAfterRemoveTurnsPluginOn(t *testing.T) {
	r := newFirstInstallRoom(t)
	r.launch(t, "start")
	r.install(t, filepath.Dir(r.manifest))
	r.waitStatus(t, fixtureServiceID, "Enabled · Running")
	r.launch(t, "plugin", "disable", fixtureServiceID)
	r.launch(t, "plugin", "remove", fixtureServiceID)
	r.install(t, filepath.Dir(r.manifest))
	r.waitStatus(t, fixtureServiceID, "Enabled · Running")
}

// A client plugin is only selected, never turned on.
func TestFirstInstallNeverTurnsClientOn(t *testing.T) {
	h := newConformanceHarness(t)
	dir := filepath.Join(h.root, "client-bundle")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, "fixture-client", filepath.Join(dir, "teamup-fixture-client"), ".")
	data, err := os.ReadFile(filepath.Join("fixture-client", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(manifest, data, 0o600); err != nil {
		t.Fatal(err)
	}
	project := h.project(t, "client-first-install")
	h.run(t, project, "start")
	h.installBundle(t, project, manifest)
	for _, line := range strings.Split(string(h.run(t, project, "plugin", "status")), "\n") {
		if fields := strings.Split(line, "\t"); len(fields) >= 2 && fields[0] == "teamup.webui" && strings.HasPrefix(fields[1], "Enabled") {
			t.Fatalf("a client plugin was turned on: %q", line)
		}
	}
	if output, err := h.runResult(project, "plugin", "enable", "teamup.webui", "--json"); err == nil {
		t.Fatalf("a client plugin can be enabled: %s", output)
	}
}

// snapshotFiles lists every file below dir with its size, as one comparable
// string.
func snapshotFiles(t *testing.T, dir string) string {
	t.Helper()
	var entries []string
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			rel, _ := filepath.Rel(dir, path)
			entries = append(entries, rel+":"+jsonNumber(info.Size())+":"+info.ModTime().UTC().Format(time.RFC3339Nano))
		}
		return nil
	})
	data, _ := json.Marshal(entries)
	return string(data)
}

func jsonNumber(n int64) string {
	data, _ := json.Marshal(n)
	return string(data)
}

// A folder pinned to the previous release's core needs nothing from the core:
// the launcher turns the plugin on at the start.
func TestFirstInstallTurnsOnForPreviousReleaseCore(t *testing.T) {
	r := newFirstInstallRoom(t)
	r.startedFile = filepath.Join(r.h.root, "service-started")
	previous := buildPreviousReleaseCore(t, r.h)
	command := exec.Command(r.h.manager, "install", previous)
	command.Dir, command.Env = r.project, r.h.env
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("pin the previous release's core: %v\n%s", err, output)
	}
	r.stopRoom(t)
	r.install(t, filepath.Dir(r.manifest))
	r.launch(t, "start")
	waitFile(t, r.startedFile, "started\n")
	r.launch(t, "plugin", "disable", fixtureServiceID)
	if err := os.Remove(r.startedFile); err != nil {
		t.Fatal(err)
	}
	r.stopRoom(t)
	r.launch(t, "start")
	time.Sleep(3 * time.Second)
	if _, err := os.Stat(r.startedFile); !os.IsNotExist(err) {
		t.Fatalf("a restart turned the plugin on again: %v", err)
	}
}

// waitFile waits for a file to hold the wanted text.
func waitFile(t *testing.T, path, want string) {
	t.Helper()
	var got []byte
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if got, _ = os.ReadFile(path); string(got) == want {
			return
		}
	}
	t.Fatalf("%s never held %q; last %q", path, want, got)
}

// buildPreviousReleaseCore builds the core of the last published release from
// its tag in this repository.
func buildPreviousReleaseCore(t *testing.T, h *conformanceHarness) string {
	t.Helper()
	source := filepath.Join(h.root, "previous-release-source")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	archive := exec.Command("git", "archive", "--format=tar", "v0.2.2")
	archive.Dir = ".."
	extract := exec.Command("tar", "-x", "-C", source)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	extract.Stdin = pipe
	if err := extract.Start(); err != nil {
		t.Fatal(err)
	}
	if err := archive.Run(); err != nil {
		t.Fatalf("git archive v0.2.2: %v", err)
	}
	if err := extract.Wait(); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(h.root, "previous-release-core")
	build := exec.Command("go", "build", "-o", output, "./cmd/teamup-core")
	build.Dir = source
	if data, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the previous release's core: %v\n%s", err, data)
	}
	return output
}

// Declining the Agent manager's Disable confirmation changes nothing: the
// stopped room stays stopped and the pending turn-on is still waiting.
func TestDecliningDisableLeavesStoppedRoomAndPendingTurnOn(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Fatalf("this case needs tmux: %v", err)
	}
	h := newConformanceHarness(t)
	h.env = replaceEnvironment(h.env, "TERM=xterm-256color", "DISPLAY=", "WAYLAND_DISPLAY=", "SSH_CONNECTION=", "NO_COLOR=")
	manager := buildTerminalMenuBundle(t, h.root, "session-manager", []string{"plugin.schema.json", "templates.schema.json"})
	project := h.project(t, "declined-disable")
	command := exec.Command(h.manager, "stop")
	command.Dir, command.Env = project, h.env
	_ = command.Run()
	h.installBundle(t, project, manager)
	pending := filepath.Join(project, ".teamup", "run", "pending-turn-on.json")
	before, err := os.ReadFile(pending)
	if err != nil || !strings.Contains(string(before), "teamup.session-manager") {
		t.Fatalf("a stopped-room install left no pending turn-on for the Agent manager: %q %v", before, err)
	}
	menu := newMenuTerminal(t, h.root, 100, 30)
	menu.open(project, h.env, h.manager, "plugin", "disable", "teamup.session-manager")
	menu.wait("Disabling the agent manager stops its managed agents.", "[y/N]")
	menu.keys("n", "Enter")
	time.Sleep(3 * time.Second)
	if after, err := os.ReadFile(pending); err != nil || string(after) != string(before) {
		t.Fatalf("declining Disable changed the pending turn-on: before=%q after=%q err=%v", before, after, err)
	}
	status, _ := h.runResult(project, "status")
	if strings.Contains(string(status), "State: running") {
		t.Fatalf("declining Disable started the room:\n%s", status)
	}
}

// Confirming the Agent manager's Disable with a turn-on pending applies the
// turn-on first and then disables it, so it ends off and nothing is pending.
func TestConfirmingDisableEndsOffWithNothingPending(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Fatalf("this case needs tmux: %v", err)
	}
	h := newConformanceHarness(t)
	h.env = replaceEnvironment(h.env, "TERM=xterm-256color", "DISPLAY=", "WAYLAND_DISPLAY=", "SSH_CONNECTION=", "NO_COLOR=")
	manager := buildTerminalMenuBundle(t, h.root, "session-manager", []string{"plugin.schema.json", "templates.schema.json"})
	project := h.project(t, "confirmed-disable")
	command := exec.Command(h.manager, "stop")
	command.Dir, command.Env = project, h.env
	_ = command.Run()
	h.installBundle(t, project, manager)
	room := &firstInstallRoom{h: h, project: project}
	menu := newMenuTerminal(t, h.root, 100, 30)
	menu.open(project, h.env, h.manager, "plugin", "disable", "teamup.session-manager")
	menu.wait("Disabling the agent manager stops its managed agents.", "[y/N]")
	menu.keys("y", "Enter")
	deadline := time.Now().Add(30 * time.Second)
	// The command is still working until the room answers; a status read
	// before then is refused, which is not a result.
	disabled := func() bool {
		command := exec.Command(h.manager, "plugin", "status")
		command.Dir, command.Env = project, h.env
		output, err := command.CombinedOutput()
		return err == nil && strings.Contains(string(output), "teamup.session-manager\tDisabled")
	}
	for !disabled() {
		if time.Now().After(deadline) {
			t.Fatalf("the Agent manager did not end disabled")
		}
		time.Sleep(300 * time.Millisecond)
	}
	if data, err := os.ReadFile(filepath.Join(project, ".teamup", "run", "pending-turn-on.json")); err == nil && strings.Contains(string(data), "teamup.session-manager") {
		t.Fatalf("a turn-on is still pending after the confirmed Disable: %s", data)
	}
	room.stopRoom(t)
	room.launch(t, "start")
	if got := room.status(t, "teamup.session-manager"); got != "Disabled" {
		t.Fatalf("a restart turned the Agent manager on again: %q", got)
	}
}
