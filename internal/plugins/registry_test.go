package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestProjectSelectionIsLocalAndDoesNotExecute(t *testing.T) {
	firstRoot := privateRegistryDirectory(t)
	secondRoot := privateRegistryDirectory(t)
	first, err := NewProjectRegistry(firstRoot, noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewProjectRegistry(secondRoot, noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "started")
	manifest, executable := writeRegistryTestManifest(t, testManagedBundleDirectory(firstRoot, "fixture.service", "1.0.0"), "fixture.service", "1.0.0", marker)
	result := selectTestBundle(t, first, manifest)
	if result.Revision != 1 || result.ManifestSHA256 == "" {
		t.Fatalf("selection = %#v", result)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("selection executed plugin: %v", err)
	}
	if got, err := second.List(context.Background()); err != nil || len(got) != 0 {
		t.Fatalf("other project selection = %#v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(firstRoot, ".teamup", "plugins.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("separate registry was created: %v", err)
	}
	document, err := toolchain.Read(firstRoot)
	if err != nil {
		t.Fatal(err)
	}
	if selected := document.Plugins["fixture.service"]; selected.Source != "local" || selected.Manifest != filepath.ToSlash(filepath.Join(".teamup", "programs", "plugins", "fixture.service", "1.0.0", strings.Repeat("a", 64), "manifest.json")) ||
		selected.ManifestSHA256 != result.ManifestSHA256 {
		t.Fatalf("toolchain selection = %#v", selected)
	}
	if _, err := first.Unregister(context.Background(), "fixture.service"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{manifest, executable} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("unselect removed bundle file %s: %v", path, err)
		}
	}
}

func TestProjectSelectionRevisionAndExplicitReplacement(t *testing.T) {
	root := privateRegistryDirectory(t)
	registry, err := NewProjectRegistry(root, noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	one, _ := writeRegistryTestManifest(t, testManagedBundleDirectory(root, "fixture.service", "1.0.0"), "fixture.service", "1.0.0", "")
	two, _ := writeRegistryTestManifest(t, testManagedBundleDirectory(root, "fixture.service", "2.0.0"), "fixture.service", "2.0.0", "")
	initial := selectTestBundle(t, registry, one)
	replayed := selectTestBundle(t, registry, one)
	if replayed.Revision != initial.Revision {
		t.Fatalf("idempotent selection = %#v", replayed)
	}
	replaced := selectTestBundle(t, registry, two)
	if replaced.Revision != 2 {
		t.Fatalf("replacement = %#v", replaced)
	}
	back := selectTestBundle(t, registry, one)
	if back.Revision != 3 {
		t.Fatalf("A-B-A revision = %#v", back)
	}
	if _, err := registry.Unregister(context.Background(), "fixture.service"); err != nil {
		t.Fatal(err)
	}
	selectedAgain := selectTestBundle(t, registry, one)
	if selectedAgain.Revision != 4 {
		t.Fatalf("remove-reselect revision = %#v", selectedAgain)
	}
}

func TestManagedSelectionLoadsAfterLocalExecutableChanges(t *testing.T) {
	root := privateRegistryDirectory(t)
	bundle := filepath.Join(root, ".teamup", "programs", "plugins", "fixture.service", "1.0.0", strings.Repeat("a", 64))
	managedManifest, executablePath := writeRegistryTestManifest(t, bundle, "fixture.service", "1.0.0", "")
	manifestHash, err := toolchain.SHA256File(managedManifest)
	if err != nil {
		t.Fatal(err)
	}
	executableHash, err := toolchain.SHA256File(executablePath)
	if err != nil {
		t.Fatal(err)
	}
	bundleHash, err := toolchain.BundleDigest(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Update(root, func(document *toolchain.Document) error {
		document.PluginRevisions["fixture.service"] = 1
		document.Plugins["fixture.service"] = toolchain.Plugin{
			Source: "local", SourceRef: filepath.Join(root, "fixture"), Version: "1.0.0", Revision: 1,
			Manifest:       filepath.ToSlash(filepath.Join(".teamup", "programs", "plugins", "fixture.service", "1.0.0", strings.Repeat("a", 64), "manifest.json")),
			ManifestSHA256: manifestHash, ExecutableSHA256: executableHash, BundleSHA256: bundleHash,
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	registry, err := NewProjectRegistry(root, noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	selection, err := registry.Get(context.Background(), "fixture.service")
	if err != nil || Evaluate(&selection, nil).State != PluginStateRegistered {
		t.Fatalf("managed selection = %#v, %v", selection, err)
	}
	if err := os.WriteFile(executablePath, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	selection, err = registry.Get(context.Background(), "fixture.service")
	if err != nil || Evaluate(&selection, nil).State != PluginStateRegistered {
		t.Fatalf("drifted executable selection = %#v, %v", selection, err)
	}
}

func TestProjectSelectionLoadsEditedManifest(t *testing.T) {
	root := privateRegistryDirectory(t)
	registry, err := NewProjectRegistry(root, noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := writeRegistryTestManifest(t, testManagedBundleDirectory(root, "fixture.service", "1.0.0"), "fixture.service", "1.0.0", "")
	selectTestBundle(t, registry, manifest)
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	document["resource_disclosures"] = map[string]any{"network": "changed"}
	data, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, data, 0o600); err != nil {
		t.Fatal(err)
	}
	selected, err := registry.Get(context.Background(), "fixture.service")
	if err != nil {
		t.Fatal(err)
	}
	if status := Evaluate(&selected, nil); status.State != PluginStateRegistered {
		t.Fatalf("edited selection state = %q", status.State)
	}
	if err := registry.WithRegistration(context.Background(), "fixture.service", func(Registration) error { return nil }); err != nil {
		t.Fatalf("edited selection was refused: %v", err)
	}
	updated := selectTestBundle(t, registry, manifest)
	if updated.Revision != 2 {
		t.Fatalf("explicit reselection = %#v", updated)
	}
}

func TestProjectSelectionRemovalChecksOnlyProjectReference(t *testing.T) {
	root := privateRegistryDirectory(t)
	registry, err := NewProjectRegistry(root, ReferenceCheckerFunc(func(context.Context, string) error { return ErrPluginStillEnabled }))
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := writeRegistryTestManifest(t, testManagedBundleDirectory(root, "fixture.service", "1.0.0"), "fixture.service", "1.0.0", "")
	// Seed the selection without invoking the blocking checker.
	seedRegistry, err := NewProjectRegistry(root, noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	selectTestBundle(t, seedRegistry, manifest)
	secondManifest, _ := writeRegistryTestManifest(t, testManagedBundleDirectory(root, "fixture.service", "2.0.0"), "fixture.service", "2.0.0", "")
	if err := replaceTestBundle(registry, secondManifest); !errors.Is(err, ErrPluginStillEnabled) {
		t.Fatalf("enabled selection replacement error = %v", err)
	}
	if _, err := registry.Unregister(context.Background(), "fixture.service"); !errors.Is(err, ErrPluginStillEnabled) {
		t.Fatalf("enabled selection removal error = %v", err)
	}
	if _, err := registry.Get(context.Background(), "fixture.service"); err != nil {
		t.Fatalf("blocked removal changed selection: %v", err)
	}
}

func TestProjectSelectionRejectsUnsupportedToolchain(t *testing.T) {
	root := privateRegistryDirectory(t)
	path := toolchain.Path(root)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	document["format_version"] = 1
	data, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewProjectRegistry(root, noProjectReferences()); err == nil {
		t.Fatal("unsupported toolchain format was accepted")
	}
}

func privateRegistryDirectory(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	teamup := filepath.Join(root, ".teamup")
	if err := os.Mkdir(teamup, 0o700); err != nil {
		t.Fatal(err)
	}
	projectID := generatePluginTestID(t, "prj", 0x51)
	binding := []byte(`{"format_version":1,"project_id":"` + projectID + `"}`)
	if err := os.WriteFile(filepath.Join(teamup, "project.json"), binding, 0o600); err != nil {
		t.Fatal(err)
	}
	document := toolchain.Document{
		FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core: toolchain.Core{Source: "local", SourceRef: filepath.Join(root, "fixture"), Version: "test", Commit: "test", BuildTime: "test",
			ExecutableSHA256: strings.Repeat("0", 64)},
		Plugins: map[string]toolchain.Plugin{},
	}
	if err := toolchain.Create(root, document); err != nil {
		t.Fatalf("write fixture toolchain: %v", err)
	}
	return root
}

func noProjectReferences() ReferenceChecker {
	return ReferenceCheckerFunc(func(context.Context, string) error { return nil })
}

func testManagedBundleDirectory(root, pluginID, version string) string {
	return filepath.Join(root, ".teamup", "programs", "plugins", pluginID, version, strings.Repeat("a", 64))
}

// selectTestBundle simulates the installer's project-local selection for tests
// of the registry and runtime. Production selection is owned by plugininstall.
func selectTestBundle(t *testing.T, registry *Registry, manifestPath string) Registration {
	t.Helper()
	if err := replaceTestBundle(registry, manifestPath); err != nil {
		t.Fatalf("select fixture bundle: %v", err)
	}
	manifest, err := LoadManifest(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	registration, err := registry.Get(context.Background(), manifest.PluginID)
	if err != nil {
		t.Fatal(err)
	}
	return registration
}

func replaceTestBundle(registry *Registry, manifestPath string) error {
	manifest, err := LoadManifest(manifestPath)
	if err != nil {
		return err
	}
	fingerprint, err := toolchain.SHA256File(manifestPath)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(registry.root, manifest.Path)
	if err != nil || !strings.HasPrefix(relative, filepath.Join(".teamup", "programs", "plugins")+string(filepath.Separator)) {
		return errors.New("test manifest must be in a managed bundle")
	}
	relative = filepath.ToSlash(relative)
	executableSHA, err := toolchain.SHA256File(manifest.Entrypoint.Executable)
	if err != nil {
		return err
	}
	bundleSHA, err := toolchain.BundleDigest(filepath.Dir(manifest.Path))
	if err != nil {
		return err
	}
	return toolchain.Update(registry.root, func(document *toolchain.Document) error {
		current, exists := document.Plugins[manifest.PluginID]
		if exists && (current.Manifest != relative || current.ManifestSHA256 != fingerprint || current.ExecutableSHA256 != executableSHA || current.BundleSHA256 != bundleSHA || current.Version != manifest.PluginVersion) {
			if err := registry.references.CheckPluginUnreferenced(context.Background(), manifest.PluginID); err != nil {
				return err
			}
		}
		if exists && current.Manifest == relative && current.ManifestSHA256 == fingerprint && current.ExecutableSHA256 == executableSHA && current.BundleSHA256 == bundleSHA && current.Version == manifest.PluginVersion {
			return nil
		}
		revision := document.PluginRevisions[manifest.PluginID] + 1
		document.PluginRevisions[manifest.PluginID] = revision
		document.Plugins[manifest.PluginID] = toolchain.Plugin{
			Source: "local", SourceRef: filepath.Join(registry.root, "fixture"), Version: manifest.PluginVersion, Revision: revision,
			Manifest: relative, ManifestSHA256: fingerprint, ExecutableSHA256: executableSHA, BundleSHA256: bundleSHA,
		}
		return nil
	})
}

func writeRegistryTestManifest(t *testing.T, directory, pluginID, version, marker string) (string, string) {
	t.Helper()
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	executableName := toolchain.ProgramName("fixture-service")
	executable := filepath.Join(directory, executableName)
	script := "#!/bin/sh\nexit 0\n"
	if marker != "" {
		script = "#!/bin/sh\nprintf 'started\\n' > '" + marker + "'\n"
	}
	if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	document := map[string]any{
		"manifest_version": ManifestVersion,
		"plugin_id":        pluginID, "component_kind": "service", "display_name": "Fixture Service",
		"plugin_version": version, "protocol": map[string]any{"min": PluginProtocolVersion, "max": PluginProtocolVersion},
		"entrypoint":           map[string]any{"executable": executableName, "arguments": []string{}},
		"operations":           []any{},
		"resource_disclosures": map[string]any{"network": "none"},
	}
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(directory, "manifest.json")
	if err := os.WriteFile(manifest, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return manifest, executable
}
