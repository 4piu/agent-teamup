package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/cli/commandset"
	pluginmanifest "github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestBuildPluginSourceBundle(t *testing.T) {
	const executable = `"executable" : "teamup-fixture"`
	root, manifest := sourceBundleFixture(t, executable)

	bundle, err := buildPlugin(t.Context(), root, filepath.Join(root, "bundles"), "fixture")
	if err != nil {
		t.Fatal(err)
	}

	binary := "teamup-fixture"
	want := manifest
	if runtime.GOOS == "windows" {
		binary += ".exe"
		want = strings.Replace(want, executable, `"executable" : "teamup-fixture.exe"`, 1)
	}
	if _, err := os.Stat(filepath.Join(bundle, binary)); err != nil {
		t.Error(err)
	}
	got, err := os.ReadFile(filepath.Join(bundle, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte(want)) {
		t.Errorf("staged manifest = %q, want %q", got, want)
	}
}

func TestBuildPluginRejectsWrongSourceEntrypointOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows source manifest naming")
	}
	for _, binary := range []string{"other-program", "teamup-fixture.exe"} {
		t.Run(binary, func(t *testing.T) {
			root, _ := sourceBundleFixture(t, fmt.Sprintf(`"executable": %q`, binary))
			_, err := buildPlugin(t.Context(), root, filepath.Join(root, "bundles"), "fixture")
			if !errors.Is(err, pluginmanifest.ErrInvalidManifest) {
				t.Errorf("buildPlugin error = %v, want invalid plugin manifest", err)
			}
		})
	}
}

func TestBuildPluginRejectsAmbiguousSourceEntrypointOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows source manifest naming")
	}
	const executable = `"executable": "teamup-fixture"`
	for _, test := range []struct {
		field, before, after string
	}{
		{
			field: "entrypoint", before: `"operations":`,
			after: `"Entrypoint": {"executable": "other-program", "arguments": []}, "operations":`,
		},
		{
			field: "executable", before: executable,
			after: executable + `, "Executable": "other-program"`,
		},
	} {
		t.Run(test.field, func(t *testing.T) {
			root, manifest := sourceBundleFixture(t, executable)
			path := filepath.Join(root, "plugins", "fixture", "manifest.json")
			manifest = strings.Replace(manifest, test.before, test.after, 1)
			if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := buildPlugin(t.Context(), root, filepath.Join(root, "bundles"), "fixture")
			if !errors.Is(err, pluginmanifest.ErrInvalidManifest) {
				t.Errorf("buildPlugin error = %v, want invalid plugin manifest", err)
			}
		})
	}
}

func sourceBundleFixture(t *testing.T, executable string) (root, manifest string) {
	t.Helper()
	root = t.TempDir()
	module := filepath.Join(root, "plugins", "fixture")
	program := filepath.Join(module, "cmd", "teamup-fixture")
	if err := os.MkdirAll(program, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest = `{
  "manifest_version": 2,
  "plugin_id": "teamup.fixture",
  "component_kind": "client",
  "display_name": "teamup-fixture",
  "plugin_version": "0.1.0-dev",
  "protocol": {"min": 2, "max": 2},
  "entrypoint": {
    "arguments": ["teamup-fixture"],
    ` + executable + `
  },
  "operations": []
}
`
	for path, data := range map[string]string{
		filepath.Join(module, "go.mod"):        "module example.com/fixture\n\ngo 1.26.0\n",
		filepath.Join(module, "manifest.json"): manifest,
		filepath.Join(program, "main.go"):      "package main\nfunc main() {}\n",
	} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root, manifest
}

func TestParseInstallFromSelectors(t *testing.T) {
	got, ok, err := parseFrom([]string{"--from", "/checkout", "--core", "--plugin", "webui"})
	if err != nil || !ok || got.source != "/checkout" || !got.core || len(got.plugins) != 1 || got.plugins[0] != "webui" {
		t.Fatalf("parseFrom = %#v, %v, %v", got, ok, err)
	}
	if _, ok, err := parseFrom([]string{"/tmp/core"}); err != nil || ok {
		t.Fatalf("prebuilt parse = %v, %v", ok, err)
	}
}

func TestInstallTransactionFaultBoundariesRestoreWholeProject(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a native build of the session manager")
	}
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
	// A dirty checkout still installs and records and prints its source identity.
	output, err := os.CreateTemp(t.TempDir(), "install-output")
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stdout
	os.Stdout = output
	installErr := installFrom(selected, fromOptions{source: source, core: true})
	os.Stdout = original
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	if installErr != nil {
		t.Fatal(installErr)
	}
	text, err := os.ReadFile(output.Name())
	if err != nil || !strings.Contains(string(text), " (uncommitted changes).") {
		t.Fatalf("dirty output: %s, %v", text, err)
	}
	doc, err := toolchain.Read(root)
	if err != nil || doc.Core.Origin.Dirty == nil || !*doc.Core.Origin.Dirty {
		t.Fatalf("dirty source: %+v, %v", doc.Core.Origin, err)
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

// The selected config files and record files roll back independently of the
// content-addressed program store. Unselected plugin config stays untouched.
func TestTransactionBackupRestoresRecordSelectionsAndPublishedBundles(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, ".teamup")
	oldBundle := filepath.Join(state, "programs", "plugins", "selected", "1.0", "old")
	if err := os.MkdirAll(oldBundle, 0700); err != nil {
		t.Fatal(err)
	}
	originals := map[string]string{
		"toolchain.json":               "old-record",
		"plugin-bundles.json":          "old-ledger",
		"config/plugins/selected.json": "old-config",
	}
	for rel, value := range originals {
		path := filepath.Join(state, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	backup, err := makeTransactionBackup(root, filepath.Join(t.TempDir(), "rollback"), []string{"selected", "new", "selected"})
	if err != nil {
		t.Fatal(err)
	}
	for rel := range originals {
		if err := os.WriteFile(filepath.Join(state, filepath.FromSlash(rel)), []byte("changed"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"new", "unselected"} {
		if err := os.WriteFile(filepath.Join(state, "config", "plugins", id+".json"), []byte("new-config"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	newBundle := filepath.Join(state, "programs", "plugins", "selected", "1.0", "new")
	if err := os.MkdirAll(newBundle, 0700); err != nil {
		t.Fatal(err)
	}
	if err := backup.restore(root); err != nil {
		t.Fatal(err)
	}
	for rel, want := range originals {
		data, err := os.ReadFile(filepath.Join(state, filepath.FromSlash(rel)))
		if err != nil || string(data) != want {
			t.Errorf("%s=%q err=%v", rel, data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(state, "config", "plugins", "new.json")); !os.IsNotExist(err) {
		t.Errorf("new selected config remains: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(state, "config", "plugins", "unselected.json")); err != nil || string(data) != "new-config" {
		t.Errorf("unselected config changed: %q %v", data, err)
	}
	if _, err := os.Stat(newBundle); !os.IsNotExist(err) {
		t.Errorf("new program remains: %v", err)
	}
	if _, err := os.Stat(oldBundle); err != nil {
		t.Errorf("old program lost: %v", err)
	}
}

func TestUnsupportedSourceKindsFailBeforeInspection(t *testing.T) {
	for _, source := range []string{"git:x@y", "release:1.0"} {
		if _, err := inspectSource(source); err == nil || err.Error() != "This source isn't supported yet. Use --from <folder>." {
			t.Fatalf("inspectSource(%q) = %v", source, err)
		}
	}
}

// AT-503 A-3: a name outside webui and session-manager is refused before any build.
func TestInstallFromRefusesUnknownPluginName(t *testing.T) {
	source := t.TempDir()
	if err := os.MkdirAll(filepath.Join(source, "cmd", "teamup"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", source}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	err := installFrom(project.Project{}, fromOptions{source: source, plugins: []string{"no-such-plugin"}})
	if err == nil || err.Error() != "Unknown plugin no-such-plugin." {
		t.Fatalf("installFrom = %v", err)
	}
}

// LR-U2: use the real install entry point and fail after defaults publication.
func TestLRInstallRollbackRestoresPluginConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a native build of the session manager")
	}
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

// A second run's sweep that starts after the first run created its folder but
// before it locked it must not remove it (install.md §5.3 rule 1).
func TestClaimRunFolderSweepNeverTakesUnlockedNewFolder(t *testing.T) {
	root := t.TempDir()
	second := make(chan string, 1)
	afterRunFolderCreated = func() {
		afterRunFolderCreated = nil
		go func() {
			dir, lock, err := claimRunFolder(root)
			if err != nil {
				t.Errorf("second claim: %v", err)
				second <- ""
				return
			}
			_ = lock.Close()
			second <- dir
		}()
		time.Sleep(300 * time.Millisecond)
	}
	t.Cleanup(func() { afterRunFolderCreated = nil })
	first, lock, err := claimRunFolder(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if dir := <-second; dir == first {
		t.Fatalf("second run reused the first run's folder")
	}
	if _, err := os.Stat(first); err != nil {
		t.Fatalf("first run's folder was removed: %v", err)
	}
}

func TestClaimRunFolderSweepsOnlyUnlockedFolders(t *testing.T) {
	root := t.TempDir()
	stale := filepath.Join(root, "run-stale")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	held, heldLock, err := claimRunFolder(root)
	if err != nil {
		t.Fatal(err)
	}
	defer heldLock.Close()
	dir, lock, err := claimRunFolder(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("unlocked leftover kept: %v", err)
	}
	if _, err := os.Stat(held); err != nil {
		t.Fatalf("locked folder removed: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
}

func TestNoProtectFlag(t *testing.T) {
	for _, args := range [][]string{{"--from", "/checkout", "--confirm-protected"}, {"/tmp/core", "--confirm-protected"}, {"--confirm-protected"}, {"/tmp/core", "--sha256", "--confirm-protected"}} {
		err := runInstall(args)
		want := "usage: teamup install SOURCE [--sha256 DIGEST]"
		if args[0] == "--from" {
			want = "usage: teamup install --from <dir> [--core] [--plugin <name>]"
		}
		if err == nil || err.Error() != want {
			t.Errorf("%v: %v, want %s", args, err, want)
		}
	}
	if strings.Contains(commandset.Index(true, false), "protect") {
		t.Error("help still offers protect")
	}
}

func TestNoProtectCommandUsesUnknownDispatch(t *testing.T) {
	t.Chdir(t.TempDir())
	const want = `Unknown command "protect". See "teamup help".`
	for _, args := range [][]string{{"protect"}, {"protect", "on"}} {
		got := run(args)
		if got == nil || got.Error() != want {
			t.Errorf("%v: %v, want %v", args, got, want)
		}
	}
}
