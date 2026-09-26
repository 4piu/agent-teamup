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
)

func TestInstallLocalExactSelectionAndRevision(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	marker := filepath.Join(bundle, "started")
	if err := os.WriteFile(filepath.Join(bundle, "fixture-service"), []byte(fmt.Sprintf("#!/bin/sh\nprintf started > %q\n", marker)), 0o700); err != nil {
		t.Fatal(err)
	}
	result, err := InstallLocal(context.Background(), root, bundle, unreferenced())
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
	if selection.Source != "local" || selection.Revision != 1 || selection.Manifest != filepath.Join(".teamup", "plugins", "fixture.service", "1.0.0", result.Digest, "manifest.json") {
		t.Fatalf("exact toolchain selection = %#v", selection)
	}
	if selection.ManifestSHA256 == "" || selection.ExecutableSHA256 == "" {
		t.Fatalf("missing selected digests: %#v", selection)
	}
	if info, err := os.Stat(filepath.Dir(result.ManifestPath)); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("managed bundle directory mode = %v, %v", info, err)
	}
	if info, err := os.Stat(result.ManifestPath); err != nil || info.Mode().Perm() != 0o400 {
		t.Fatalf("managed manifest mode = %v, %v", info, err)
	}
	replayed, err := InstallLocal(context.Background(), root, bundle, unreferenced())
	if err != nil || replayed.Changed || replayed.Revision != 1 {
		t.Fatalf("idempotent install = %#v, %v", replayed, err)
	}
	second := testBundle(t, "2.0.0")
	changed, err := InstallLocal(context.Background(), root, second, unreferenced())
	if err != nil || !changed.Changed || changed.Revision != 2 {
		t.Fatalf("replacement = %#v, %v", changed, err)
	}
	back, err := InstallLocal(context.Background(), root, bundle, unreferenced())
	if err != nil || back.Revision != 3 || back.Digest != result.Digest {
		t.Fatalf("explicit previous selection = %#v, %v", back, err)
	}
}

func TestInstallLocalRejectsReferencedSelectionWithoutChangingPin(t *testing.T) {
	root := testProject(t)
	first := testBundle(t, "1.0.0")
	if _, err := InstallLocal(context.Background(), root, first, unreferenced()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(toolchain.Path(root))
	if err != nil {
		t.Fatal(err)
	}
	second := testBundle(t, "2.0.0")
	blocked := plugins.ReferenceCheckerFunc(func(context.Context, string) error { return plugins.ErrPluginStillEnabled })
	if _, err := InstallLocal(context.Background(), root, second, blocked); !errors.Is(err, plugins.ErrPluginStillEnabled) {
		t.Fatalf("enabled selection replacement error = %v", err)
	}
	after, err := os.ReadFile(toolchain.Path(root))
	if err != nil || string(before) != string(after) {
		t.Fatalf("blocked replacement changed toolchain: %v", err)
	}
}

func TestInstallLocalWithoutLicense(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	if err := os.Remove(filepath.Join(bundle, "LICENSE")); err != nil {
		t.Fatal(err)
	}
	selected, err := InstallLocal(context.Background(), root, bundle, unreferenced())
	if err != nil {
		t.Fatalf("install without license: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(selected.ManifestPath), "LICENSE")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected installed license: %v", err)
	}
	if _, err := InspectOwnedBundles(root); err != nil {
		t.Fatalf("inspect license-free bundle: %v", err)
	}
	if replayed, err := InstallLocal(context.Background(), root, bundle, unreferenced()); err != nil || replayed.Changed {
		t.Fatalf("repeat license-free install: %#v, %v", replayed, err)
	}
}

func TestInstallLocalRejectsIncompleteOrUnsafeBundle(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	if err := os.Remove(filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, bundle, unreferenced()); err == nil {
		t.Fatal("accepted bundle without third-party notices")
	}
	if err := os.WriteFile(filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt"), []byte("no third-party dependencies"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(bundle, "LICENSE"), filepath.Join(bundle, "extra-link")); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, bundle, unreferenced()); err == nil {
		t.Fatal("accepted symlink in bundle")
	}
	doc, err := toolchain.Read(root)
	if err != nil || len(doc.Plugins) != 0 {
		t.Fatalf("rejected bundle changed selection: %#v, %v", doc.Plugins, err)
	}
}

func TestInstallLocalDetectsExistingBundleDrift(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	selected, err := InstallLocal(context.Background(), root, bundle, unreferenced())
	if err != nil {
		t.Fatal(err)
	}
	managedExecutable := filepath.Join(filepath.Dir(selected.ManifestPath), "fixture-service")
	if err := os.Chmod(managedExecutable, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedExecutable, []byte("changed"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, bundle, unreferenced()); err == nil {
		t.Fatal("accepted changed managed bundle")
	}
}

func TestOwnershipLedgerSurvivesSelectionUpdateAndRemoval(t *testing.T) {
	root := testProject(t)
	first := testBundle(t, "1.0.0")
	second := testBundle(t, "2.0.0")
	selectedFirst, err := InstallLocal(context.Background(), root, first, unreferenced())
	if err != nil {
		t.Fatal(err)
	}
	selectedSecond, err := InstallLocal(context.Background(), root, second, unreferenced())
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
	store := filepath.Join(root, ".teamup", "plugins")
	if err := os.Mkdir(store, 0o700); err != nil {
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

func TestPluginConfigDefaultsBootstrapAndPreserveActiveAcrossSelections(t *testing.T) {
	root := testProject(t)
	first := testBundle(t, "1.0.0")
	writeTestDefaults(t, first, "first")
	one, err := InstallLocal(context.Background(), root, first, unreferenced())
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(root, ".teamup", "plugin-config", "fixture.service")
	active := filepath.Join(config, "active", "nested", "settings.json")
	candidateOne := filepath.Join(config, "defaults", "1.0.0-"+one.Digest, "nested", "settings.json")
	if data, err := os.ReadFile(active); err != nil || string(data) != "first" {
		t.Fatalf("initial active settings = %q, %v", data, err)
	}
	if data, err := os.ReadFile(candidateOne); err != nil || string(data) != "first" {
		t.Fatalf("initial defaults = %q, %v", data, err)
	}
	if err := os.WriteFile(active, []byte("user edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := testBundle(t, "2.0.0")
	writeTestDefaults(t, second, "second")
	two, err := InstallLocal(context.Background(), root, second, unreferenced())
	if err != nil {
		t.Fatal(err)
	}
	candidateTwo := filepath.Join(config, "defaults", "2.0.0-"+two.Digest, "nested", "settings.json")
	if data, err := os.ReadFile(candidateTwo); err != nil || string(data) != "second" {
		t.Fatalf("upgrade defaults = %q, %v", data, err)
	}
	if data, err := os.ReadFile(active); err != nil || string(data) != "user edit" {
		t.Fatalf("upgrade changed active settings = %q, %v", data, err)
	}
	for _, bundle := range []string{second, first} {
		if _, err := InstallLocal(context.Background(), root, bundle, unreferenced()); err != nil {
			t.Fatalf("reselection: %v", err)
		}
	}
	if data, err := os.ReadFile(active); err != nil || string(data) != "user edit" {
		t.Fatalf("reselection changed active settings = %q, %v", data, err)
	}
	if _, err := InspectOwnedConfig(root); err != nil {
		t.Fatalf("config inventory: %v", err)
	}
}

func TestPluginConfigExistingEmptyActiveIsNotInitialized(t *testing.T) {
	root := testProject(t)
	active := filepath.Join(root, ".teamup", "plugin-config", "fixture.service", "active")
	if err := os.MkdirAll(active, 0o700); err != nil {
		t.Fatal(err)
	}
	bundle := testBundle(t, "1.0.0")
	writeTestDefaults(t, bundle, "packaged")
	if _, err := InstallLocal(context.Background(), root, bundle, unreferenced()); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(active)
	if err != nil || len(entries) != 0 {
		t.Fatalf("existing empty active directory changed: %v, %v", entries, err)
	}
}

func TestPluginConfigCandidateConflictFailsWithoutSelectionChange(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	writeTestDefaults(t, bundle, "packaged")
	selected, err := InstallLocal(context.Background(), root, bundle, unreferenced())
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(toolchain.Path(root))
	if err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(root, ".teamup", "plugin-config", "fixture.service", "defaults", "1.0.0-"+selected.Digest, "nested", "settings.json")
	if err := os.Chmod(candidate, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(candidate, []byte("conflict"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, bundle, unreferenced()); err == nil {
		t.Fatal("conflicting candidate accepted")
	}
	after, err := os.ReadFile(toolchain.Path(root))
	if err != nil || string(before) != string(after) {
		t.Fatalf("failed reinstall changed selection: %v", err)
	}
}

func TestPluginConfigRejectsExecutableDefaultBeforeSelection(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	writeTestDefaults(t, bundle, "packaged")
	if err := os.Chmod(filepath.Join(bundle, "config-defaults", "nested", "settings.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, bundle, unreferenced()); err == nil {
		t.Fatal("executable config default accepted")
	}
	doc, err := toolchain.Read(root)
	if err != nil || len(doc.Plugins) != 0 {
		t.Fatalf("rejected defaults changed selection: %v, %v", doc.Plugins, err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".teamup", "plugin-config")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed defaults left config tree: %v", err)
	}
	if _, err := InspectOwnedBundles(root); err != nil {
		t.Fatalf("failed defaults left an unowned bundle: %v", err)
	}
}

func writeTestDefaults(t *testing.T, bundle, contents string) {
	t.Helper()
	directory := filepath.Join(bundle, "config-defaults", "nested")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "settings.json"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func testProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	doc := toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core: toolchain.Core{Source: "local", Version: "test", Commit: "test", BuildTime: "test",
			ExecutableSHA256: strings.Repeat("0", 64)}}
	if err := toolchain.Create(root, doc); err != nil {
		t.Fatal(err)
	}
	return root
}

func testBundle(t *testing.T, version string) string {
	t.Helper()
	bundle := filepath.Join(t.TempDir(), "bundle")
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"fixture-service": "#!/bin/sh\nexit 0\n", "LICENSE": "fixture license",
		"THIRD_PARTY_NOTICES.txt": "no third-party dependencies",
	} {
		mode := os.FileMode(0o600)
		if name == "fixture-service" {
			mode = 0o700
		}
		if err := os.WriteFile(filepath.Join(bundle, name), []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
	}
	manifest := map[string]any{
		"manifest_version": plugins.ManifestVersion, "plugin_id": "fixture.service", "component_kind": "service",
		"display_name": "Fixture Service", "plugin_version": version,
		"protocol":      map[string]any{"min": plugins.PluginProtocolVersion, "max": plugins.PluginProtocolVersion},
		"entrypoint":    map[string]any{"executable": "fixture-service", "arguments": []string{}},
		"startup_modes": []string{"manual"}, "requested_permissions": []string{"service.publish"},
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

func unreferenced() plugins.ReferenceChecker {
	return plugins.ReferenceCheckerFunc(func(context.Context, string) error { return nil })
}
