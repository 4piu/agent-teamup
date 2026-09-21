//go:build linux

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCopilotConnectorBootstrapBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "copilot-connector")
	extensionPath := filepath.Join(projectPath, ".github", "extensions", "teamup", "extension.mjs")
	siblingPath := filepath.Join(projectPath, ".github", "extensions", "other", "extension.mjs")
	if err := os.MkdirAll(filepath.Dir(siblingPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(siblingPath, []byte("// keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dryRun := harness.mustRun(t, projectPath, "connector", "copilot", "install", "--dry-run")
	if !strings.Contains(dryRun, "Dry run only") || !strings.Contains(dryRun, "teamup.copilot/1") {
		t.Fatalf("dry-run output = %s", dryRun)
	}
	if _, err := os.Stat(extensionPath); !os.IsNotExist(err) {
		t.Fatalf("dry run created extension: %v", err)
	}

	installedOutput := harness.mustRun(t, projectPath, "connector", "copilot", "install")
	if !strings.Contains(installedOutput, "Copilot connector installed") ||
		!strings.Contains(installedOutput, "--experimental") ||
		!strings.Contains(installedOutput, "project extensions must be enabled and trusted") {
		t.Fatalf("install output = %s", installedOutput)
	}
	installed, err := os.ReadFile(extensionPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(installed, []byte(harness.bin)) ||
		!bytes.Contains(installed, []byte(`["connector", "copilot", "bridge"]`)) ||
		!bytes.Contains(installed, []byte(`@github/copilot-sdk/extension`)) {
		t.Fatalf("installed extension is incomplete:\n%s", installed)
	}
	second := harness.mustRun(t, projectPath, "connector", "copilot", "install")
	if !strings.Contains(second, "0 project file changes") {
		t.Fatalf("second install output = %s", second)
	}

	uninstalled := harness.mustRun(t, projectPath, "connector", "copilot", "uninstall")
	if !strings.Contains(uninstalled, "Copilot connector uninstalled") {
		t.Fatalf("uninstall output = %s", uninstalled)
	}
	if _, err := os.Stat(extensionPath); !os.IsNotExist(err) {
		t.Fatalf("uninstall left extension: %v", err)
	}
	if sibling, err := os.ReadFile(siblingPath); err != nil || string(sibling) != "// keep\n" {
		t.Fatalf("uninstall changed sibling: %q, %v", sibling, err)
	}
	if info, err := os.Stat(filepath.Dir(extensionPath)); err != nil || !info.IsDir() {
		t.Fatalf("uninstall removed parent directory: %v", err)
	}
}

func TestCopilotConnectorBootstrapCollisionBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "copilot-collision")
	extensionPath := filepath.Join(projectPath, ".github", "extensions", "teamup", "extension.mjs")
	if err := os.MkdirAll(filepath.Dir(extensionPath), 0o755); err != nil {
		t.Fatal(err)
	}
	foreign := []byte("// foreign extension\n")
	if err := os.WriteFile(extensionPath, foreign, 0o644); err != nil {
		t.Fatal(err)
	}
	output, err := harness.run(projectPath, nil, "connector", "copilot", "install")
	if err == nil || !strings.Contains(output, "refusing to replace a non-Teamup Copilot extension") {
		t.Fatalf("collision install: err=%v output=%q", err, output)
	}
	if after, readErr := os.ReadFile(extensionPath); readErr != nil || !bytes.Equal(after, foreign) {
		t.Fatalf("collision changed: %q, %v", after, readErr)
	}
	output, err = harness.run(projectPath, nil, "connector", "copilot", "uninstall")
	if err == nil || !strings.Contains(output, "refusing to remove a non-Teamup Copilot extension") {
		t.Fatalf("collision uninstall: err=%v output=%q", err, output)
	}
}
