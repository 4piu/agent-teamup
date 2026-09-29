package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestLocalProjectInstallAndUpdate(t *testing.T) {
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	projectRoot := filepath.Join(t.TempDir(), "project with space")
	if err := os.Mkdir(projectRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := project.Init(context.Background(), projectRoot); err != nil {
		t.Fatal(err)
	}
	sourceDir := t.TempDir()
	first := buildCore(t, repo, filepath.Join(sourceDir, "teamup-first"), "1.2.3", "first")
	second := buildCore(t, repo, filepath.Join(sourceDir, "teamup-second"), "1.2.4", "second")
	install := func(binary string, more ...string) error {
		args := append([]string{"local", "--project", projectRoot, "--binary", binary}, more...)
		cmd := exec.Command(filepath.Join(repo, "scripts", "install.sh"), args...)
		output, err := cmd.CombinedOutput()
		if err != nil {
			return &installError{err, string(output)}
		}
		return nil
	}
	if err := install(first, "--expected-sha256", strings.Repeat("0", 64)); err == nil {
		t.Fatal("accepted incorrect expected digest")
	}
	target := filepath.Join(projectRoot, ".teamup", "bin", "teamup-core")
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("target exists after failed validation: %v", err)
	}
	if err := install(first); err != nil {
		t.Fatal(err)
	}
	if err := toolchain.VerifyCore(projectRoot, target); err != nil {
		t.Fatal(err)
	}
	firstDoc, err := toolchain.Read(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	if firstDoc.Core.Source != "local" || firstDoc.Core.Version != "1.2.3" {
		t.Fatalf("unexpected first core: %+v", firstDoc.Core)
	}
	relativeBinary, err := filepath.Rel(projectRoot, first)
	if err != nil {
		t.Fatal(err)
	}
	installFromProject := func(args ...string) {
		t.Helper()
		cmd := exec.Command(filepath.Join(repo, "scripts", "install.sh"), args...)
		cmd.Dir = projectRoot
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("install from project %v: %v\n%s", args, err, output)
		}
	}
	installFromProject("local", "--project", ".", "--binary", relativeBinary)
	installFromProject("local", "--binary", relativeBinary)
	emptyProject := exec.Command(filepath.Join(repo, "scripts", "install.sh"), "local", "--project", "", "--binary", relativeBinary)
	emptyProject.Dir = projectRoot
	if output, err := emptyProject.CombinedOutput(); err == nil || !strings.Contains(string(output), "usage:") {
		t.Fatalf("explicit empty --project was accepted: %v\n%s", err, output)
	}
	if err := toolchain.VerifyCore(projectRoot, target); err != nil {
		t.Fatalf("relative/default project installation: %v", err)
	}
	// Emulate an interruption after the binary rename and before pin publication.
	backup := filepath.Join(projectRoot, ".teamup", "bin", ".teamup-backup-test")
	if err := os.Link(target, backup); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(projectRoot, ".teamup", "bin", ".teamup-stage-test")
	secondBytes, err := os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stage, secondBytes, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stage, target); err != nil {
		t.Fatal(err)
	}
	secondSHA, err := toolchain.SHA256File(second)
	if err != nil {
		t.Fatal(err)
	}
	recovery := `{"format_version":1,"old_sha256":"` + firstDoc.Core.ExecutableSHA256 + `","new_sha256":"` + secondSHA + `","backup":".teamup-backup-test"}`
	if err := os.WriteFile(filepath.Join(projectRoot, ".teamup", "core-install.json"), []byte(recovery), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := install(first); err != nil {
		t.Fatalf("interrupted update recovery: %v", err)
	}
	if err := toolchain.VerifyCore(projectRoot, target); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(backup); !os.IsNotExist(err) {
		t.Fatalf("backup remains after recovery: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(projectRoot, ".teamup", "core-install.json")); !os.IsNotExist(err) {
		t.Fatalf("recovery record remains: %v", err)
	}
	manifest := filepath.Join(projectRoot, ".teamup", "plugins", "fixture.plugin", "1.0.0", strings.Repeat("a", 64), "manifest.json")
	if err := os.MkdirAll(filepath.Dir(manifest), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundleSHA, err := toolchain.BundleDigest(filepath.Dir(manifest))
	if err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Update(projectRoot, func(doc *toolchain.Document) error {
		doc.PluginRevisions["fixture.plugin"] = 1
		doc.Plugins["fixture.plugin"] = toolchain.Plugin{Source: "local", Version: "1.0.0", Revision: 1,
			Manifest:       filepath.Join(".teamup", "plugins", "fixture.plugin", "1.0.0", strings.Repeat("a", 64), "manifest.json"),
			ManifestSHA256: strings.Repeat("b", 64), BundleSHA256: bundleSHA, ExecutableSHA256: strings.Repeat("c", 64)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := install(second); err != nil {
		t.Fatal(err)
	}
	if err := toolchain.VerifyCore(projectRoot, target); err != nil {
		t.Fatal(err)
	}
	secondDoc, err := toolchain.Read(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	if secondDoc.Core.Version != "1.2.4" || secondDoc.Core.ExecutableSHA256 == firstDoc.Core.ExecutableSHA256 {
		t.Fatalf("core was not updated: %+v", secondDoc.Core)
	}
	if secondDoc.Plugins["fixture.plugin"].Revision != 1 || secondDoc.PluginRevisions["fixture.plugin"] != 1 {
		t.Fatal("core update lost plugin selection")
	}
	linkedSource := filepath.Join(sourceDir, "linked-teamup")
	if err := os.Symlink(second, linkedSource); err != nil {
		t.Fatal(err)
	}
	if err := install(linkedSource); err == nil {
		t.Fatal("accepted symbolic-link source executable")
	}
	if err := toolchain.VerifyCore(projectRoot, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, target); err != nil {
		t.Fatal(err)
	}
	if err := install(second); err == nil {
		t.Fatal("accepted symbolic-link target executable")
	}
	if info, err := os.Lstat(target); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("unsafe target was changed: %v, %v", info, err)
	}
}

type installError struct {
	err    error
	output string
}

func (e *installError) Error() string { return e.err.Error() + ": " + e.output }

func buildCore(t *testing.T, repo, output, version, commit string) string {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", output, "-ldflags", "-X github.com/4piu/agent-teamup/internal/buildinfo.Version="+version+" -X github.com/4piu/agent-teamup/internal/buildinfo.Commit="+commit, "./cmd/teamup-core")
	cmd.Dir = repo
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build core: %v: %s", err, data)
	}
	return output
}
