//go:build linux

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
	if err := os.WriteFile(file, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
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
	for _, line := range strings.Split(string(r.h.run(t, r.project, "plugin", "status")), "\n") {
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
	r.h.run(t, r.project, "stop")
}

// A plugin installed for the first time into a running room is turned on and
// starts.
func TestFirstInstallTurnsPluginOnInRunningRoom(t *testing.T) {
	r := newFirstInstallRoom(t)
	r.h.run(t, r.project, "start")
	output := r.install(t, filepath.Dir(r.manifest))
	if !strings.Contains(output, fixtureServiceID+" is on.") && !strings.Contains(output, "Teamup Lifecycle Fixture Service is on.") {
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
	r.h.run(t, r.project, "start")
	r.waitStatus(t, fixtureServiceID, "Enabled · Running")
	// The turn-on is spent: turn it off, restart the room, it stays off.
	r.h.run(t, r.project, "plugin", "disable", fixtureServiceID)
	r.stopRoom(t)
	r.h.run(t, r.project, "start")
	if got := r.status(t, fixtureServiceID); got != "Disabled" {
		t.Fatalf("a spent turn-on came back at the next start: %q", got)
	}
}

// Installing again what is already installed leaves its enablement alone.
func TestReinstallKeepsPluginOff(t *testing.T) {
	r := newFirstInstallRoom(t)
	r.h.run(t, r.project, "start")
	r.install(t, filepath.Dir(r.manifest))
	r.waitStatus(t, fixtureServiceID, "Enabled · Running")
	r.h.run(t, r.project, "plugin", "disable", fixtureServiceID)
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
	r.h.run(t, r.project, "start")
	if got := r.status(t, fixtureServiceID); got != "Disabled" {
		t.Fatalf("a second install in a stopped room turned the plugin on at start: %q", got)
	}
}

// After `plugin remove` the plugin is not installed any more, so installing it
// again turns it on.
func TestInstallAfterRemoveTurnsPluginOn(t *testing.T) {
	r := newFirstInstallRoom(t)
	r.h.run(t, r.project, "start")
	r.install(t, filepath.Dir(r.manifest))
	r.waitStatus(t, fixtureServiceID, "Enabled · Running")
	r.h.run(t, r.project, "plugin", "disable", fixtureServiceID)
	r.h.run(t, r.project, "plugin", "remove", fixtureServiceID)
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
