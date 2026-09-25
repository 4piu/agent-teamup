package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagerDispatchesToProjectCore(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping manager build and project installation")
	}
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	projectRoot := filepath.Join(root, "project")
	for _, path := range []string{bin, projectRoot} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	manager := filepath.Join(bin, "teamup")
	bootstrap := filepath.Join(root, "core-source")
	for path, pkg := range map[string]string{manager: "./cmd/teamup-manager", bootstrap: "./cmd/teamup"} {
		command := exec.Command("go", "build", "-o", path, pkg)
		command.Dir = repo
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", pkg, err, output)
		}
	}
	run := func(dir, executable string, args ...string) (string, error) {
		command := exec.Command(executable, args...)
		command.Dir = dir
		output, err := command.CombinedOutput()
		return string(output), err
	}
	if output, err := run(projectRoot, manager, "help", "install"); err != nil || !strings.Contains(output, "teamup install") {
		t.Fatalf("standalone help: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "init", "."); err != nil {
		t.Fatalf("manager init: %v\n%s", err, output)
	}
	if _, err := os.Lstat(filepath.Join(projectRoot, ".teamup", "toolchain.json")); !os.IsNotExist(err) {
		t.Fatalf("init unexpectedly selected a core: %v", err)
	}
	if output, err := run(projectRoot, manager, "version", "--json"); err != nil || !strings.Contains(output, `"core_status":"not_installed"`) {
		t.Fatalf("init-only version: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err == nil || !strings.Contains(output, "selected core is unavailable") {
		t.Fatalf("unpinned project was not rejected: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "install", bootstrap, "--sha256", strings.Repeat("0", 64)); err == nil || !strings.Contains(output, "SHA-256") {
		t.Fatalf("mismatched digest accepted: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "install", bootstrap); err != nil {
		t.Fatalf("project install: %v\n%s", err, output)
	}
	pinned := filepath.Join(projectRoot, ".teamup", "bin", "teamup-core")
	if _, err := os.Stat(pinned); err != nil {
		t.Fatalf("selected core: %v", err)
	}
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err != nil || !strings.Contains(output, `"plugins":[]`) {
		t.Fatalf("manager did not dispatch plugin list: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "connector", "claude", "install", "--dry-run"); err != nil || !strings.Contains(output, "Dry run only") {
		t.Fatalf("manager did not dispatch connector command: %v\n%s", err, output)
	}
	bundle := filepath.Join(root, "plugin-bundle")
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"manifest.json":           `{"manifest_version":1,"plugin_id":"fixture.client","component_kind":"client","display_name":"Fixture Client","plugin_version":"1.0.0","protocol":{"min":1,"max":1},"entrypoint":{"executable":"fixture-client","arguments":[]},"startup_modes":["manual"],"requested_permissions":[],"operations":[]}`,
		"fixture-client":          "#!/bin/sh\nexit 0\n",
		"LICENSE":                 "fixture license\n",
		"THIRD_PARTY_NOTICES.txt": "none\n",
	}
	for name, contents := range files {
		mode := os.FileMode(0o600)
		if name == "fixture-client" {
			mode = 0o700
		}
		if err := os.WriteFile(filepath.Join(bundle, name), []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
	}
	if output, err := run(projectRoot, manager, "install", bundle); err != nil || !strings.Contains(output, "not enabled") {
		t.Fatalf("manager plugin install: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err != nil || !strings.Contains(output, "fixture.client") {
		t.Fatalf("manager plugin selection: %v\n%s", err, output)
	}
	hiddenBootstrap := bootstrap + ".hidden"
	if err := os.Rename(bootstrap, hiddenBootstrap); err != nil {
		t.Fatal(err)
	}
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err != nil || !strings.Contains(output, `"fixture.client"`) {
		t.Fatalf("selected project unexpectedly depends on bootstrap core: %v\n%s", err, output)
	}
	if err := os.Rename(hiddenBootstrap, bootstrap); err != nil {
		t.Fatal(err)
	}
	if output, err := run(projectRoot, manager, "not-a-command"); err == nil || !strings.Contains(output, "unknown command") {
		t.Fatalf("manager did not preserve core usage error: %v\n%s", err, output)
	}
	tampered := filepath.Join(projectRoot, ".teamup", "bin", "tampered")
	if err := os.WriteFile(tampered, []byte("tampered"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tampered, pinned); err != nil {
		t.Fatal(err)
	}
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err == nil || !strings.Contains(output, "selected core is unavailable or invalid") {
		t.Fatalf("manager fell back after pin drift: %v\n%s", err, output)
	}
	if err := os.Remove(pinned); err != nil {
		t.Fatal(err)
	}
	if output, err := run(projectRoot, manager, "version", "--json"); err != nil || !strings.Contains(output, `"core_status":"invalid"`) {
		t.Fatalf("manager did not report missing selected core: %v\n%s", err, output)
	}
}
