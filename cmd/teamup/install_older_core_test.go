//go:build !windows

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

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
	buildVersioned(t, "./cmd/teamup", launcher, "dev")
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

	bundle := filepath.Join(root, "bundle")
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	executable := toolchain.ProgramName("fixture-service")
	manifest, err := json.Marshal(map[string]any{
		"manifest_version": 2, "plugin_id": "fixture.service", "component_kind": "service",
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
	if output := run("install", bundle); !strings.Contains(output, "Fixture Service turns on when the room starts.") {
		t.Fatalf("stopped-room install output:\n%s", output)
	}
	run("start")
	if output := run("plugin", "status", "fixture.service"); !strings.Contains(output, "Fixture Service") {
		t.Fatalf("pinned core could not observe the selection:\n%s", output)
	}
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
	if bytes.Contains(data, []byte("\"pending_enable\"")) {
		return errors.New("unknown field pending_enable")
	}
`, 1)
	dir := t.TempDir()
	oldSource := filepath.Join(dir, "toolchain.go")
	if err := os.WriteFile(oldSource, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	overlayData, err := json.Marshal(map[string]map[string]string{"Replace": {source: oldSource}})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlay, overlayData, 0o600); err != nil {
		t.Fatal(err)
	}
	return overlay
}
