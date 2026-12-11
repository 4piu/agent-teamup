package packageacquire

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

func privateStageFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if _, err := project.Init(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, ".teamup")
}

func TestCleanupStagesRemovesOnlyVerifiedCrashStages(t *testing.T) {
	state := privateStageFixture(t)
	download := filepath.Join(state, ".download-Abc123")
	if err := os.WriteFile(download, []byte("partial archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	packageDir := filepath.Join(state, ".package-Xyz789")
	if err := os.Mkdir(packageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packageDir, "teamup-core"), []byte("partial core"), 0o700); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(state, "user.txt")
	if err := os.WriteFile(foreign, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	removed, err := CleanupStages(state)
	if err != nil || len(removed) != 2 {
		t.Fatalf("cleanup: %v, removed %v", err, removed)
	}
	for _, path := range []string{download, packageDir} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stage remains: %s: %v", path, err)
		}
	}
	if contents, err := os.ReadFile(foreign); err != nil || string(contents) != "keep" {
		t.Fatalf("foreign file changed: %q, %v", contents, err)
	}
}

func TestCleanupStagesChecksNamesAndTypes(t *testing.T) {
	for _, variant := range []string{"download_symlink", "download_hardlink", "download_mode", "package_symlink", "package_hardlink", "package_mode", "malformed_name"} {
		t.Run(variant, func(t *testing.T) {
			state := t.TempDir()
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			download := filepath.Join(state, ".download-Abc123")
			pkg := filepath.Join(state, ".package-Xyz789")
			if err := os.Mkdir(pkg, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(download, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			inside := filepath.Join(pkg, "manifest.json")
			if err := os.WriteFile(inside, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			switch variant {
			case "download_symlink":
				if err := os.Remove(download); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, download); err != nil {
					t.Fatal(err)
				}
			case "download_hardlink":
				if err := os.Remove(download); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(outside, download); err != nil {
					t.Fatal(err)
				}
			case "download_mode":
				if err := os.Chmod(download, 0o644); err != nil {
					t.Fatal(err)
				}
			case "package_symlink":
				if err := os.Remove(inside); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, inside); err != nil {
					t.Fatal(err)
				}
			case "package_hardlink":
				if err := os.Remove(inside); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(outside, inside); err != nil {
					t.Fatal(err)
				}
			case "package_mode":
				if err := os.Chmod(pkg, 0o755); err != nil {
					t.Fatal(err)
				}
			case "malformed_name":
				if err := os.Rename(download, filepath.Join(state, ".download-unsafe_name")); err != nil {
					t.Fatal(err)
				}
			}
			removed, err := CleanupStages(state)
			retained := variant == "download_symlink" || variant == "package_symlink" || variant == "malformed_name"
			if retained && err == nil {
				t.Fatal("accepted stage with unexpected name or type")
			}
			if !retained && (err != nil || len(removed) != 2) {
				t.Fatalf("cleanup with changed metadata: %v, removed %v", err, removed)
			}
			if contents, err := os.ReadFile(outside); err != nil || string(contents) != "keep" {
				t.Fatalf("external file changed: %q, %v", contents, err)
			}
			if _, err := os.Lstat(pkg); retained && err != nil {
				t.Fatalf("package stage removed: %v", err)
			}
		})
	}
}

func TestStageIdentityToleratesEditButNotReplacement(t *testing.T) {
	state := privateStageFixture(t)
	path := filepath.Join(state, ".download-Abc123")
	if err := os.WriteFile(path, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	inventory, err := InspectStages(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyStagePath(path, inventory.identities[path]); err != nil {
		t.Fatalf("edited stage refused: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := verifyStagePath(path, inventory.identities[path]); err == nil {
		t.Fatal("a folder in place of the stage file was accepted")
	}
}
