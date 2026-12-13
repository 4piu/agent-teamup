//go:build !windows

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

const pinnedCoreDispatch = "pinned core handled plugin status"

func TestFirstInstallLeavesSelectionReadableByPinnedCore(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping launcher and pinned core builds")
	}
	root := t.TempDir()
	project := filepath.Join(root, "room")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(root, "teamup")
	core := filepath.Join(root, "older-core")
	releaseAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "test release unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(releaseAPI.Close)
	t.Setenv("TEAMUP_RELEASE_API_BASE", releaseAPI.URL)
	buildVersioned(t, "./cmd/teamup", launcher, "0.3.0")
	buildVersioned(t, "./cmd/teamup-core", core, "0.2.0", "-overlay", strictPinnedCoreOverlay(t))

	run := func(args ...string) string {
		t.Helper()
		command := exec.Command(launcher, args...)
		command.Dir = project
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("teamup %v: %v\n%s", args, err, output)
		}
		return string(output)
	}
	run("init", ".")
	run("install", core)
	t.Cleanup(func() {
		command := exec.Command(launcher, "stop")
		command.Dir = project
		if output, err := command.CombinedOutput(); err != nil && !t.Failed() {
			t.Errorf("stop mixed-build room: %v\n%s", err, output)
		}
	})
	run("start")
	run("stop")

	bundle := makeTurnOnFixture(t, root, "fixture.service")
	if output := run("install", bundle); !strings.Contains(output, "fixture.service turns on when the room starts.") {
		t.Fatalf("stopped-room install output:\n%s", output)
	}
	if output := run("start"); !strings.Contains(output, "It starts on 0.2.0") {
		t.Fatalf("start did not fall back to the pinned core:\n%s", output)
	}
	if output := run("plugin", "status", "fixture.service"); !strings.Contains(output, "State: Enabled · Stopped") {
		t.Fatalf("pinned core could not observe the selection:\n%s", output)
	}

	// Start the pinned core directly so the first operator command to reach
	// this room through the launcher still has a pending turn-on.
	run("plugin", "disable", "fixture.service")
	run("plugin", "remove", "fixture.service")
	run("stop")
	run("install", bundle)
	pinned := exec.Command(corePath(project), "start")
	pinned.Dir = project
	if output, err := pinned.CombinedOutput(); err != nil {
		t.Fatalf("start the pinned core directly: %v\n%s", err, output)
	}
	if output := run("plugin", "status", "fixture.service"); !strings.Contains(output, pinnedCoreDispatch) ||
		!strings.Contains(output, "State: Enabled · Stopped") {
		t.Fatalf("the pinned core did not execute status after the launcher applied the turn-on:\n%s", output)
	}
}

func makeTurnOnFixture(t *testing.T, root, id string) string {
	t.Helper()
	bundle := filepath.Join(root, "bundle")
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	executable := toolchain.ProgramName("fixture-service")
	manifest, err := json.Marshal(map[string]any{
		"manifest_version": 2, "plugin_id": id, "component_kind": "service",
		"display_name": "Fixture Service", "plugin_version": "1.0.0",
		"protocol":   map[string]int{"min": 2, "max": 2},
		"entrypoint": map[string]any{"executable": executable, "arguments": []string{}},
		"operations": []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string][]byte{
		"manifest.json":           manifest,
		"LICENSE":                 []byte("fixture license\n"),
		"THIRD_PARTY_NOTICES.txt": []byte("fixture has no third-party dependencies\n"),
		executable:                []byte("#!/bin/sh\nexit 1\n"),
	} {
		mode := os.FileMode(0o600)
		if name == executable {
			mode = 0o700
		}
		if err := os.WriteFile(filepath.Join(bundle, name), contents, mode); err != nil {
			t.Fatal(err)
		}
	}
	return bundle
}

// strictPinnedCoreOverlay gives the separately built core the strict selection
// reader of a core that predates pending turn-ons.
func strictPinnedCoreOverlay(t *testing.T) string {
	t.Helper()
	source, err := filepath.Abs(filepath.Join("..", "..", "internal", "toolchain", "toolchain.go"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	const decoder = "func (p *Plugin) UnmarshalJSON(data []byte) error {"
	if !strings.Contains(string(data), decoder) {
		t.Fatal("plugin selection decoder moved")
	}
	legacy := strings.Replace(string(data), decoder, decoder+`
	var selection map[string]json.RawMessage
	if err := json.Unmarshal(data, &selection); err != nil {
		return err
	}
	for key := range selection {
		switch key {
		case "source", "source_ref", "version", "revision", "archive_sha256", "executable_sha256",
			"manifest", "manifest_sha256", "bundle_sha256":
		default:
			return fmt.Errorf("unknown field %q", key)
		}
	}
`, 1)
	dir := t.TempDir()
	oldSource := filepath.Join(dir, "toolchain.go")
	if err := os.WriteFile(oldSource, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatch, err := filepath.Abs(filepath.Join("..", "..", "internal", "cli", "cli.go"))
	if err != nil {
		t.Fatal(err)
	}
	dispatchSource, err := os.ReadFile(dispatch)
	if err != nil {
		t.Fatal(err)
	}
	const entry = "func Run(args []string, getenv Environment, stdout, stderr io.Writer) int {"
	if !strings.Contains(string(dispatchSource), entry) {
		t.Fatal("core entry point moved")
	}
	marked := strings.Replace(string(dispatchSource), entry, entry+`
	if len(args) > 1 && args[0] == "plugin" && args[1] == "status" {
		defer fmt.Fprintln(stdout, "`+pinnedCoreDispatch+`")
	}
`, 1)
	oldDispatch := filepath.Join(dir, "cli.go")
	if err := os.WriteFile(oldDispatch, []byte(marked), 0o600); err != nil {
		t.Fatal(err)
	}
	overlayData, err := json.Marshal(map[string]map[string]string{"Replace": {source: oldSource, dispatch: oldDispatch}})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlay, overlayData, 0o600); err != nil {
		t.Fatal(err)
	}
	return overlay
}
