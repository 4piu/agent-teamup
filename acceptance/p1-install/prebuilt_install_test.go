//go:build acceptance

package p1install

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These cases replace scripts/install_test.go (TestLocalProjectInstallAndUpdate)
// property by property, through the compiled entry's `teamup install <core>`.
// See README.md for the old-case to new-property mapping.

func buildVersioned(t *testing.T, output, version string) string {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", output, "-ldflags", "-X github.com/4piu/agent-teamup/internal/buildinfo.Version="+version+" -X github.com/4piu/agent-teamup/internal/buildinfo.Commit=p1fixture", "./cmd/teamup-core")
	cmd.Dir, cmd.Env = moduleRoot, append(os.Environ(), goEnv...)
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build core %s: %v\n%s", version, err, data)
	}
	return output
}

func TestPrebuiltInstallProperties(t *testing.T) {
	s := newSandbox(t)
	s.installEntry()
	s.initProject()
	first := buildVersioned(t, filepath.Join(s.root, "teamup-first"), "1.2.3")
	second := buildVersioned(t, filepath.Join(s.root, "teamup-second"), "1.2.4")
	target := filepath.Join(s.project, ".teamup", "programs", "core", "teamup-core")
	pinnedVersion := func() string {
		out := s.must(s.project, "version", "--json")
		return out
	}

	t.Run("wrong digest is refused and leaves no core", func(t *testing.T) {
		s.expectRefusal(s.project, "SHA-256", "install", first, "--sha256", strings.Repeat("0", 64))
		if _, err := os.Lstat(target); !os.IsNotExist(err) {
			t.Fatalf("target exists after failed validation: %v", err)
		}
	})
	t.Run("install selects a core that runs, from a path with a space", func(t *testing.T) {
		s.must(s.project, "install", first)
		if !strings.Contains(pinnedVersion(), `"version":"1.2.3"`) {
			t.Fatalf("selected core is not the installed build:\n%s", pinnedVersion())
		}
		s.must(s.project, "plugin", "list", "--json")
	})
	t.Run("a relative source path installs", func(t *testing.T) {
		relative, err := filepath.Rel(s.project, first)
		if err != nil {
			t.Fatal(err)
		}
		s.must(s.project, "install", relative)
		s.must(s.project, "plugin", "list", "--json")
	})
	t.Run("install outside a project is refused", func(t *testing.T) {
		s.expectRefusal(s.root, "install requires an initialized project", "install", first)
	})
	t.Run("interrupted update is recovered by the next install", func(t *testing.T) {
		backup := filepath.Join(s.project, ".teamup", "programs", "core", ".teamup-backup-test")
		if err := os.Link(target, backup); err != nil {
			t.Fatal(err)
		}
		firstSHA, secondSHA := sha256File(t, first), sha256File(t, second)
		stage := filepath.Join(s.project, ".teamup", "programs", "core", ".teamup-stage-test")
		data, err := os.ReadFile(second)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stage, data, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(stage, target); err != nil {
			t.Fatal(err)
		}
		recovery := `{"format_version":1,"old_sha256":"` + firstSHA + `","new_sha256":"` + secondSHA + `","backup":".teamup-backup-test"}`
		if err := os.WriteFile(filepath.Join(s.project, ".teamup", "core-install.json"), []byte(recovery), 0o600); err != nil {
			t.Fatal(err)
		}
		s.must(s.project, "install", first)
		if got := sha256File(t, target); got != firstSHA {
			t.Fatalf("recovered core is %s, want the first build %s", got, firstSHA)
		}
		for _, leftover := range []string{backup, filepath.Join(s.project, ".teamup", "core-install.json")} {
			if _, err := os.Lstat(leftover); !os.IsNotExist(err) {
				t.Fatalf("%s remains after recovery: %v", leftover, err)
			}
		}
	})
	t.Run("a core update keeps the plugin selection", func(t *testing.T) {
		bundle := filepath.Join(s.root, "bundle")
		if err := os.MkdirAll(bundle, 0o700); err != nil {
			t.Fatal(err)
		}
		build := exec.Command("go", "build", "-o", filepath.Join(bundle, "teamup-session-manager"), "./cmd/teamup-session-manager")
		build.Dir, build.Env = filepath.Join(moduleRoot, "plugins", "session-manager"), append(os.Environ(), goEnv...)
		if data, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build session-manager: %v\n%s", err, data)
		}
		for _, name := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
			data, err := os.ReadFile(filepath.Join(moduleRoot, "plugins", "session-manager", name))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bundle, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		s.must(s.project, "install", bundle)
		listed := s.must(s.project, "plugin", "list", "--json")
		s.must(s.project, "install", second)
		if !strings.Contains(pinnedVersion(), `"version":"1.2.4"`) {
			t.Fatal("core was not updated")
		}
		if after := s.must(s.project, "plugin", "list", "--json"); after != listed {
			t.Fatalf("core update changed the plugin selection:\nbefore: %s\nafter:  %s", listed, after)
		}
	})
	t.Run("a symbolic-link source is refused", func(t *testing.T) {
		link := filepath.Join(s.root, "linked-teamup")
		if err := os.Symlink(second, link); err != nil {
			t.Fatal(err)
		}
		before := sha256File(t, target)
		out, errOut, code := s.run(s.project, "install", link)
		if code == 0 {
			t.Fatalf("accepted a symbolic-link source executable:\n%s%s", out, errOut)
		}
		if sha256File(t, target) != before {
			t.Fatal("refused install changed the core")
		}
	})
	t.Run("a symbolic-link target is refused and left alone", func(t *testing.T) {
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(second, target); err != nil {
			t.Fatal(err)
		}
		if _, _, code := s.run(s.project, "install", second); code == 0 {
			t.Fatal("accepted a symbolic-link target executable")
		}
		if info, err := os.Lstat(target); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("unsafe target was changed: %v, %v", info, err)
		}
	})
}
