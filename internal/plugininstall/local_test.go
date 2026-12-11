package plugininstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
	"github.com/4piu/agent-teamup/testenv"
)

func TestInstallLocalExactSelectionAndRevision(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	marker := filepath.Join(bundle, "started")
	if err := os.WriteFile(filepath.Join(bundle, toolchain.ProgramName("fixture-service")), []byte(fmt.Sprintf("#!/bin/sh\nprintf started > %q\n", marker)), 0o700); err != nil {
		t.Fatal(err)
	}
	result, err := InstallLocal(context.Background(), root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed || result.Revision != 1 || len(result.Digest) != 64 {
		t.Fatalf("first install = %#v", result)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("installation executed plugin: %v", err)
	}
	document, err := toolchain.Read(root)
	if err != nil {
		t.Fatal(err)
	}
	selection := document.Plugins["fixture.service"]
	if selection.Source != "local" || selection.Revision != 1 || selection.Manifest != filepath.ToSlash(filepath.Join(".teamup", "programs", "plugins", "fixture.service", "1.0.0", result.Digest, "manifest.json")) {
		t.Fatalf("exact toolchain selection = %#v", selection)
	}
	if selection.ManifestSHA256 == "" || selection.ExecutableSHA256 == "" || selection.BundleSHA256 != result.Digest {
		t.Fatalf("missing selected digests: %#v", selection)
	}
	testenv.AssertPrivateFixture(t, filepath.Dir(result.ManifestPath), os.ModeDir|0o700)
	testenv.AssertPrivateFixture(t, result.ManifestPath, 0o400)
	replayed, err := InstallLocal(context.Background(), root, bundle)
	if err != nil || replayed.Changed || replayed.Revision != 1 {
		t.Fatalf("idempotent install = %#v, %v", replayed, err)
	}
	second := testBundle(t, "2.0.0")
	changed, err := InstallLocal(context.Background(), root, second)
	if err != nil || !changed.Changed || changed.Revision != 2 {
		t.Fatalf("replacement = %#v, %v", changed, err)
	}
	back, err := InstallLocal(context.Background(), root, bundle)
	if err != nil || back.Revision != 3 || back.Digest != result.Digest {
		t.Fatalf("explicit previous selection = %#v, %v", back, err)
	}
}

func TestInstallLocalWithSharedPluginFiles(t *testing.T) {
	root := testProject(t)
	state := filepath.Join(root, ".teamup")
	bundle := testBundle(t, "1.0.0")
	programName := toolchain.ProgramName("fixture-service")
	testenv.MakeFixtureAccessible(t, state, 0o755)
	testenv.MakeFixtureAccessible(t, bundle, 0o775)
	testenv.MakeFixtureAccessible(t, filepath.Join(bundle, "manifest.json"), 0o664)
	testenv.MakeFixtureAccessible(t, filepath.Join(bundle, programName), 0o775)
	defaults := filepath.Join(bundle, defaultsDirectory)
	if err := os.Mkdir(defaults, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(defaults, defaultsFile)
	if err := os.WriteFile(settings, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	testenv.MakeFixtureAccessible(t, defaults, 0o775)
	testenv.MakeFixtureAccessible(t, settings, 0o664)

	installed, err := InstallLocal(t.Context(), root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if !installed.Changed {
		t.Fatal("initial install did not publish a selection")
	}
	published := filepath.Dir(installed.ManifestPath)
	testenv.MakeFixtureAccessible(t, published, 0o775)
	testenv.MakeFixtureAccessible(t, filepath.Join(published, defaultsDirectory), 0o775)
	testenv.MakeFixtureAccessible(t, filepath.Join(published, defaultsDirectory, defaultsFile), 0o664)
	testenv.MakeFixtureAccessible(t, installed.ManifestPath, 0o664)
	testenv.MakeFixtureAccessible(t, filepath.Join(published, programName), 0o775)
	if _, err := plugins.LoadManifest(installed.ManifestPath); err != nil {
		t.Fatal(err)
	}
	if replayed, err := InstallLocal(t.Context(), root, bundle); err != nil || replayed.Changed || replayed.Digest != installed.Digest {
		t.Fatalf("repeat install = %+v, %v", replayed, err)
	}
}

func TestInstallLocalRejectsMissingProgram(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	if err := os.Remove(filepath.Join(bundle, toolchain.ProgramName("fixture-service"))); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(t.Context(), root, bundle); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("install with missing program returned %v", err)
	}
}

func TestInstallLocalReplacesSelectionWithoutDeletingOldBundle(t *testing.T) {
	root := testProject(t)
	first := testBundle(t, "1.0.0")
	old, err := InstallLocal(context.Background(), root, first)
	if err != nil {
		t.Fatal(err)
	}
	second := testBundle(t, "2.0.0")
	replaced, err := InstallLocal(context.Background(), root, second)
	if err != nil || !replaced.Changed || replaced.Revision != 2 {
		t.Fatalf("selection replacement = %#v, %v", replaced, err)
	}
	document, err := toolchain.Read(root)
	if err != nil || document.Plugins["fixture.service"].Version != "2.0.0" {
		t.Fatalf("new selection = %#v, %v", document.Plugins["fixture.service"], err)
	}
	if _, err := os.Stat(old.ManifestPath); err != nil {
		t.Fatalf("previous immutable bundle was removed: %v", err)
	}
}

func TestInstallLocalWithoutLicense(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	if err := os.Remove(filepath.Join(bundle, "LICENSE")); err != nil {
		t.Fatal(err)
	}
	selected, err := InstallLocal(context.Background(), root, bundle)
	if err != nil {
		t.Fatalf("install without license: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(selected.ManifestPath), "LICENSE")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected installed license: %v", err)
	}
	if _, err := InspectOwnedBundles(root); err != nil {
		t.Fatalf("inspect license-free bundle: %v", err)
	}
	if replayed, err := InstallLocal(context.Background(), root, bundle); err != nil || replayed.Changed {
		t.Fatalf("repeat license-free install: %#v, %v", replayed, err)
	}
}

func TestInstallLocalRejectsIncompleteOrUnsafeBundle(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	if err := os.Remove(filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, bundle); err == nil {
		t.Fatal("accepted bundle without third-party notices")
	}
	if err := os.WriteFile(filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt"), []byte("no third-party dependencies"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(bundle, "extra-link")); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, bundle); err == nil {
		t.Fatal("accepted a link to a folder in the bundle")
	}
	doc, err := toolchain.Read(root)
	if err != nil || len(doc.Plugins) != 0 {
		t.Fatalf("rejected bundle changed selection: %#v, %v", doc.Plugins, err)
	}
}

func TestInstallLocalDetectsExistingBundleDrift(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	selected, err := InstallLocal(context.Background(), root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	managedExecutable := filepath.Join(filepath.Dir(selected.ManifestPath), toolchain.ProgramName("fixture-service"))
	if err := os.Chmod(managedExecutable, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedExecutable, []byte("changed"), 0o700); err != nil {
		t.Fatal(err)
	}
	again, err := InstallLocal(context.Background(), root, bundle)
	if err != nil {
		t.Fatalf("reinstall over an edited bundle failed: %v", err)
	}
	if again.Digest != selected.Digest {
		t.Fatalf("reinstall digest = %s, want %s", again.Digest, selected.Digest)
	}
	restored, err := os.ReadFile(managedExecutable)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(bundle, toolchain.ProgramName("fixture-service")))
	if err != nil {
		t.Fatal(err)
	}
	if string(restored) != string(original) {
		t.Fatalf("edited file was not restored: %q", restored)
	}
}

func TestInstallLocalAcceptsLinkedBundleMember(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	if err := os.Link(filepath.Join(bundle, "LICENSE"), filepath.Join(bundle, "LICENSE-copy")); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if _, err := InstallLocal(context.Background(), root, bundle); err != nil {
		t.Fatalf("install with a second link to a member: %v", err)
	}
}

func TestOwnershipLedgerSurvivesSelectionUpdateAndRemoval(t *testing.T) {
	root := testProject(t)
	first := testBundle(t, "1.0.0")
	second := testBundle(t, "2.0.0")
	selectedFirst, err := InstallLocal(context.Background(), root, first)
	if err != nil {
		t.Fatal(err)
	}
	selectedSecond, err := InstallLocal(context.Background(), root, second)
	if err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Update(root, func(doc *toolchain.Document) error {
		delete(doc.Plugins, "fixture.service")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	inventory, err := InspectOwnedBundles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory.Bundles) != 2 || inventory.Files[selectedFirst.ManifestPath] == "" || inventory.Files[selectedSecond.ManifestPath] == "" {
		t.Fatalf("deselected bundle ownership = %#v", inventory)
	}
	missing := filepath.Join(filepath.Dir(selectedFirst.ManifestPath), "LICENSE")
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectOwnedBundles(root); err != nil {
		t.Fatalf("known partial cleanup rejected: %v", err)
	}
	unknown := filepath.Join(filepath.Dir(selectedSecond.ManifestPath), "unknown")
	if err := os.WriteFile(unknown, []byte("not installer-owned"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectOwnedBundles(root); err == nil {
		t.Fatal("accepted unrecorded file inside managed bundle")
	}
}

func TestOwnershipLedgerRejectsMissingLedgerWithUnknownStore(t *testing.T) {
	root := testProject(t)
	if _, err := InspectOwnedBundles(root); err != nil {
		t.Fatalf("empty plugin store: %v", err)
	}
	store := filepath.Join(root, ".teamup", "programs", "plugins")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectOwnedBundles(root); err != nil {
		t.Fatalf("empty plugin directory: %v", err)
	}
	if err := os.Mkdir(filepath.Join(store, "unknown"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectOwnedBundles(root); err == nil {
		t.Fatal("accepted nonempty plugin store without ledger")
	}
}

func TestOwnershipLedgerRejectsPreviousSchemaWithoutMigration(t *testing.T) {
	root := testProject(t)
	if err := os.WriteFile(ledgerPath(root), []byte("{\"format_version\":2,\"bundles\":{},\"config_owners\":{}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readLedger(root); err == nil || !strings.Contains(err.Error(), "plugin bundle ledger") {
		t.Fatalf("previous ledger schema accepted: %v", err)
	}
}

func testProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	doc := toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core: toolchain.Core{Source: "local", SourceRef: filepath.Join(root, "fixture"), Version: "test", Commit: "test", BuildTime: "test",
			ExecutableSHA256: strings.Repeat("0", 64)}}
	if err := toolchain.Create(root, doc); err != nil {
		t.Fatal(err)
	}
	return root
}

func testBundle(t *testing.T, version string) string {
	t.Helper()
	bundle := filepath.Join(t.TempDir(), ".teamup", "bundle")
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		toolchain.ProgramName("fixture-service"): "#!/bin/sh\nexit 0\n", "LICENSE": "fixture license",
		"THIRD_PARTY_NOTICES.txt": "no third-party dependencies",
	} {
		mode := os.FileMode(0o600)
		if name == toolchain.ProgramName("fixture-service") {
			mode = 0o700
		}
		if err := os.WriteFile(filepath.Join(bundle, name), []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
	}
	manifest := map[string]any{
		"manifest_version": plugins.ManifestVersion, "plugin_id": "fixture.service", "component_kind": "service",
		"display_name": "Fixture Service", "plugin_version": version,
		"protocol":   map[string]any{"min": plugins.PluginProtocolVersion, "max": plugins.PluginProtocolVersion},
		"entrypoint": map[string]any{"executable": toolchain.ProgramName("fixture-service"), "arguments": []string{}},
		"operations": []any{},
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "manifest.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return bundle
}

func TestInstallLocalFollowsSourceLinks(t *testing.T) {
	t.Run("linked source folder", func(t *testing.T) {
		root := testProject(t)
		bundle := testBundle(t, "1.0.0")
		link := filepath.Join(t.TempDir(), "plugin")
		if err := os.Symlink(bundle, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := InstallLocal(context.Background(), root, link); err != nil {
			t.Fatalf("linked source folder refused: %v", err)
		}
	})
	t.Run("linked member", func(t *testing.T) {
		root := testProject(t)
		bundle := testBundle(t, "1.0.0")
		outside := filepath.Join(t.TempDir(), "LICENSE")
		license, err := os.ReadFile(filepath.Join(bundle, "LICENSE"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(outside, license, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(bundle, "LICENSE")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(bundle, "LICENSE")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		installed, err := InstallLocal(context.Background(), root, bundle)
		if err != nil {
			t.Fatalf("linked member refused: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(filepath.Dir(installed.ManifestPath), "LICENSE"))
		if err != nil || string(got) != string(license) {
			t.Fatalf("installed member = %q, %v", got, err)
		}
	})
	t.Run("link that leads nowhere", func(t *testing.T) {
		root := testProject(t)
		bundle := testBundle(t, "1.0.0")
		if err := os.Symlink(filepath.Join(bundle, "missing"), filepath.Join(bundle, "broken")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := InstallLocal(context.Background(), root, bundle); err == nil || !strings.Contains(err.Error(), "leads nowhere") {
			t.Fatalf("dangling link error = %v", err)
		}
	})
}

func TestInstalledStateNeedsNoParticularModeOrLinkCount(t *testing.T) {
	root := testProject(t)
	installed, err := InstallLocal(context.Background(), root, testBundle(t, "1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	published := filepath.Dir(installed.ManifestPath)
	testenv.MakeFixtureAccessible(t, published, 0o775)
	testenv.MakeFixtureAccessible(t, installed.ManifestPath, 0o664)
	if err := os.Link(installed.ManifestPath, filepath.Join(t.TempDir(), "second-link")); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if err := os.WriteFile(installed.ManifestPath, []byte("edited"), 0o664); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectOwnedBundles(root); err != nil {
		t.Fatalf("installed state with other modes or links refused: %v", err)
	}
}

func TestReinstallLeavesPermissionsOfLinkedFilesAlone(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	selected, err := InstallLocal(context.Background(), root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	managed := filepath.Join(filepath.Dir(selected.ManifestPath), toolchain.ProgramName("fixture-service"))
	outside := filepath.Join(t.TempDir(), "kept")
	if err := os.Link(managed, outside); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if err := os.Chmod(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("changed"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, bundle); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(outside)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("a file linked from outside changed mode: %v, %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(selected.ManifestPath), "manifest.json")); err != nil {
		t.Fatalf("selected bundle missing after reinstall: %v", err)
	}
}

func TestInterruptedRepairIsSettledByTheNextInstall(t *testing.T) {
	for _, publishedFirst := range []bool{false, true} {
		root := testProject(t)
		bundle := testBundle(t, "1.0.0")
		installed, err := InstallLocal(context.Background(), root, bundle)
		if err != nil {
			t.Fatal(err)
		}
		final := filepath.Dir(installed.ManifestPath)
		aside := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(final))), ".install-"+installed.Digest+".replaced")
		if publishedFirst {
			if err := copyTreeForTestErr(final, aside); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Rename(final, aside); err != nil {
			t.Fatal(err)
		}
		if _, err := InstallLocal(context.Background(), root, bundle); err != nil {
			t.Fatalf("install after an interrupted repair (published=%v): %v", publishedFirst, err)
		}
		if _, err := os.Stat(installed.ManifestPath); err != nil {
			t.Fatalf("bundle missing after settling: %v", err)
		}
		if _, err := os.Lstat(aside); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("set-aside copy remains: %v", err)
		}
	}
}

func copyTreeForTestErr(source, target string) error {
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, _ := filepath.Rel(source, path)
		destination := filepath.Join(target, rel)
		if entry.IsDir() {
			return os.MkdirAll(destination, 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(destination, data, 0o600)
	})
}

func TestSourceLinkDoesNotChangeWhatInstalls(t *testing.T) {
	t.Run("project root with a link is still refused", func(t *testing.T) {
		root := testProject(t)
		if err := os.WriteFile(filepath.Join(root, "file"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, "file"), filepath.Join(root, "link")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := InstallLocal(context.Background(), root, root); err == nil || !strings.Contains(err.Error(), "cannot contain the project plugin store") {
			t.Fatalf("project root as a source = %v", err)
		}
	})
	t.Run("entrypoint keeps its permissions", func(t *testing.T) {
		root := testProject(t)
		bundle := testBundle(t, "1.0.0")
		if err := os.Symlink(filepath.Join(bundle, "LICENSE"), filepath.Join(bundle, "LICENSE-link")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := InstallLocal(context.Background(), root, bundle); err != nil {
			t.Fatalf("install with an unrelated link: %v", err)
		}
	})
}

func TestDeleteInventoryIgnoresEditedPublicationStage(t *testing.T) {
	root := testProject(t)
	installed, err := InstallLocal(context.Background(), root, testBundle(t, "1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	final := filepath.Dir(installed.ManifestPath)
	stage := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(final))), ".install-"+installed.Digest)
	if err := copyTreeForTestErr(final, stage); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "manifest.json"), []byte("edited"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectOwnedBundles(root); err != nil {
		t.Fatalf("edited publication stage refused: %v", err)
	}
}
