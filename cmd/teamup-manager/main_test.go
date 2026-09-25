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
	bootstrap := filepath.Join(bin, "teamup-core")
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
	if output, err := run(projectRoot, manager, "init", "."); err != nil {
		t.Fatalf("manager init: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err == nil || !strings.Contains(output, "selected core is unavailable") {
		t.Fatalf("unpinned project was not rejected: %v\n%s", err, output)
	}
	installer := filepath.Join(repo, "scripts", "install.sh")
	if output, err := run(projectRoot, installer, "local", "--binary", bootstrap); err != nil {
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
	hiddenBootstrap := bootstrap + ".hidden"
	if err := os.Rename(bootstrap, hiddenBootstrap); err != nil {
		t.Fatal(err)
	}
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err != nil || !strings.Contains(output, `"plugins":[]`) {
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
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err == nil || !strings.Contains(output, "selected core is invalid") {
		t.Fatalf("manager fell back after pin drift: %v\n%s", err, output)
	}
	if err := os.Remove(pinned); err != nil {
		t.Fatal(err)
	}
	if output, err := run(projectRoot, manager, "version", "--json"); err == nil || !strings.Contains(output, "selected core is unavailable") {
		t.Fatalf("manager fell back after selected core disappeared: %v\n%s", err, output)
	}
}
