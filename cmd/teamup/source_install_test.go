package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

func TestParseInstallFromSelectors(t *testing.T) {
	got, ok, err := parseFrom([]string{"--from", "/checkout", "--core", "--plugin", "webui", "--confirm-protected"})
	if err != nil || !ok || got.source != "/checkout" || !got.core || !got.confirm || len(got.plugins) != 1 || got.plugins[0] != "webui" {
		t.Fatalf("parseFrom = %#v, %v, %v", got, ok, err)
	}
	if _, ok, err := parseFrom([]string{"/tmp/core"}); err != nil || ok {
		t.Fatalf("prebuilt parse = %v, %v", ok, err)
	}
}

func TestInstallTransactionFaultBoundariesRestoreWholeProject(t *testing.T) {
	repository, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "checkout")
	if out, err := exec.Command("git", "clone", "--quiet", "--no-hardlinks", repository, source).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	for _, key := range []string{"GOMODCACHE", "GOCACHE"} {
		out, err := exec.Command("go", "env", key).Output()
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(key, strings.TrimSpace(string(out)))
	}
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	selected, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := installFrom(selected, fromOptions{source: source, core: true, plugins: []string{"session-manager"}}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(source, "cmd", "teamup-core", "main.go"), filepath.Join(source, "plugins", "session-manager", "cmd", "teamup-session-manager", "main.go")} {
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteString("\nvar p1TransactionMutation = \"changed\"\n"); err != nil {
			file.Close()
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	selected, err = currentProjectAt(root)
	if err != nil {
		t.Fatal(err)
	}
	before := unitSnapshot(t, root)
	for _, point := range []string{"after_plugins_published", "core_activate", "record_write"} {
		t.Run(point, func(t *testing.T) {
			t.Setenv("TEAMUP_ENABLE_TEST_COMMANDS", "1")
			t.Setenv("TEAMUP_TEST_FAIL_AT", point)
			if err := installFrom(selected, fromOptions{source: source}); err == nil {
				t.Fatal("injected failure succeeded")
			}
			after := unitSnapshot(t, root)
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("project changed across %s\nbefore=%v\nafter=%v", point, before, after)
			}
		})
	}
}

func currentProjectAt(root string) (project.Project, error) {
	return project.Discover(context.Background(), root)
}

func unitSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.IsDir() {
			out[rel] = "d " + info.Mode().Perm().String()
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[rel] = fmt.Sprintf("%s %x", info.Mode().Perm(), sha256.Sum256(data))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTransactionBackupRestoresRecordSelectionsAndPublishedBundles(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, ".teamup")
	if err := os.MkdirAll(filepath.Join(state, "plugins", "old"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "toolchain.json"), []byte("old-record"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "plugins", "old", "bundle"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	backup, err := makeTransactionBackup(root, filepath.Join(t.TempDir(), "rollback"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "toolchain.json"), []byte("partial-new-record"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(state, "plugins", "new"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "plugins", "new", "bundle"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := backup.restore(root); err != nil {
		t.Fatal(err)
	}
	record, _ := os.ReadFile(filepath.Join(state, "toolchain.json"))
	if string(record) != "old-record" {
		t.Fatalf("record=%q", record)
	}
	if _, err := os.Stat(filepath.Join(state, "plugins", "new")); !os.IsNotExist(err) {
		t.Fatalf("new publication remains: %v", err)
	}
	old, _ := os.ReadFile(filepath.Join(state, "plugins", "old", "bundle"))
	if string(old) != "old" {
		t.Fatalf("old bundle=%q", old)
	}
}

func TestUnsupportedSourceKindsFailBeforeInspection(t *testing.T) {
	for _, source := range []string{"git:x@y", "release:1.0"} {
		if _, err := inspectSource(source); err == nil || err.Error() != "This source isn't supported yet. Use --from <folder>." {
			t.Fatalf("inspectSource(%q) = %v", source, err)
		}
	}
}

// LR-U2: use the real install entry point and fail after defaults publication.
func TestLRInstallRollbackRestoresPluginConfig(t *testing.T) {
	repository, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "checkout")
	if out, err := exec.Command("git", "clone", "--quiet", "--no-hardlinks", repository, source).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	defaults := filepath.Join(source, "plugins", "session-manager", "config-defaults", "settings.json")
	if err := os.MkdirAll(filepath.Dir(defaults), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(defaults, []byte(`{"claude_binary":"default-claude"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"GOMODCACHE", "GOCACHE"} {
		out, err := exec.Command("go", "env", key).Output()
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(key, strings.TrimSpace(string(out)))
	}
	t.Setenv("HOME", t.TempDir())
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing=%t", existing), func(t *testing.T) {
			root := t.TempDir()
			selected, err := project.Init(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			// Seed valid records through an actual plugin install, then remove the
			// defaults to represent a room whose plugin has no local settings yet.
			if err := installFrom(selected, fromOptions{source: source, core: true, plugins: []string{"session-manager"}}); err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(root, ".teamup")
			cfg := filepath.Join(state, "config", "plugins", "teamup.session-manager.json")
			if existing {
				if err := os.WriteFile(cfg, []byte(`{
  "claude_binary": "user-claude"
}
`), 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Remove(cfg); err != nil {
				t.Fatal(err)
			}
			before := map[string][]byte{}
			for _, rel := range []string{"toolchain.json", "plugin-bundles.json"} {
				data, err := os.ReadFile(filepath.Join(state, rel))
				if err != nil {
					t.Fatal(err)
				}
				before[rel] = data
			}
			var configBefore []byte
			if existing {
				configBefore, err = os.ReadFile(cfg)
				if err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("TEAMUP_ENABLE_TEST_COMMANDS", "1")
			t.Setenv("TEAMUP_TEST_FAIL_AT", "after_plugins_published")
			err = installFrom(selected, fromOptions{source: source, plugins: []string{"session-manager"}})
			if err == nil || !strings.Contains(err.Error(), "injected install failure at after_plugins_published") {
				t.Fatalf("did not reach defaults publication fault: %v", err)
			}
			for rel, want := range before {
				got, err := os.ReadFile(filepath.Join(state, rel))
				if err != nil || string(got) != string(want) {
					t.Errorf("%s changed after rollback: %q, err %v", rel, got, err)
				}
			}
			got, err := os.ReadFile(cfg)
			if existing {
				if err != nil || string(got) != string(configBefore) {
					t.Errorf("existing config changed: %q, err %v", got, err)
				}
			} else if !os.IsNotExist(err) {
				t.Errorf("new defaults file remains after rollback: %q, err %v", got, err)
			}
		})
	}
}
