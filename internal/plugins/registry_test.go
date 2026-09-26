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
	manifest, executable := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "plugin"), "fixture.service", "1.0.0", marker)
	result, err := first.Register(context.Background(), manifest, false)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed || result.Registration.Revision != 1 || result.Registration.ManifestSHA256 == "" {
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
	if selected := document.Plugins["fixture.service"]; selected.Source != "external" || selected.Manifest != manifest ||
		selected.ManifestSHA256 != result.Registration.ManifestSHA256 {
		t.Fatalf("toolchain selection = %#v", selected)
	}
	if _, err := first.Unregister(context.Background(), "fixture.service"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{manifest, executable} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("unselect removed external file %s: %v", path, err)
		}
	}
}

func TestProjectSelectionRevisionAndExplicitReplacement(t *testing.T) {
	registry, err := NewProjectRegistry(privateRegistryDirectory(t), noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	one, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "one"), "fixture.service", "1.0.0", "")
	two, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "two"), "fixture.service", "2.0.0", "")
	initial, err := registry.Register(context.Background(), one, false)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := registry.Register(context.Background(), one, false)
	if err != nil || replayed.Changed || replayed.Registration.Revision != initial.Registration.Revision {
		t.Fatalf("idempotent selection = %#v, %v", replayed, err)
	}
	if _, err := registry.Register(context.Background(), two, false); !errors.Is(err, ErrRegistrationConflict) {
		t.Fatalf("implicit replacement error = %v", err)
	}
	replaced, err := registry.Register(context.Background(), two, true)
	if err != nil || replaced.Registration.Revision != 2 {
		t.Fatalf("replacement = %#v, %v", replaced, err)
	}
	back, err := registry.Register(context.Background(), one, true)
	if err != nil || back.Registration.Revision != 3 {
		t.Fatalf("A-B-A revision = %#v, %v", back, err)
	}
	if _, err := registry.Unregister(context.Background(), "fixture.service"); err != nil {
		t.Fatal(err)
	}
	selectedAgain, err := registry.Register(context.Background(), one, false)
	if err != nil || selectedAgain.Registration.Revision != 4 {
		t.Fatalf("remove-reselect revision = %#v, %v", selectedAgain, err)
	}
}

func TestManagedSelectionVerifiesExecutableIdentity(t *testing.T) {
	root := privateRegistryDirectory(t)
	bundle := filepath.Join(root, ".teamup", "plugins", "fixture.service", "1.0.0", strings.Repeat("a", 64))
	manifestPath, executablePath := writeRegistryTestManifest(t, bundle, "fixture.service", "1.0.0", "")
	managedManifest := filepath.Join(bundle, "manifest.json")
	if err := os.Rename(manifestPath, managedManifest); err != nil {
		t.Fatal(err)
	}
	manifestHash, err := toolchain.SHA256File(managedManifest)
	if err != nil {
		t.Fatal(err)
	}
	executableHash, err := toolchain.SHA256File(executablePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Update(root, func(document *toolchain.Document) error {
		document.PluginRevisions["fixture.service"] = 1
		document.Plugins["fixture.service"] = toolchain.Plugin{
			Source: "local", Version: "1.0.0", Revision: 1,
			Manifest:       filepath.Join(".teamup", "plugins", "fixture.service", "1.0.0", strings.Repeat("a", 64), "manifest.json"),
			ManifestSHA256: manifestHash, ExecutableSHA256: executableHash,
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
	if err != nil || Evaluate(&selection, nil).State != PluginStateUnavailable {
		t.Fatalf("drifted executable selection = %#v, %v", selection, err)
	}
}

func TestProjectSelectionFingerprintDriftFailsClosed(t *testing.T) {
	registry, err := NewProjectRegistry(privateRegistryDirectory(t), noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "plugin"), "fixture.service", "1.0.0", "")
	if _, err := registry.Register(context.Background(), manifest, false); err != nil {
		t.Fatal(err)
	}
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
	if status := Evaluate(&selected, nil); status.State != PluginStateUnavailable {
		t.Fatalf("drifted selection state = %q", status.State)
	}
	if err := registry.WithRegistration(context.Background(), "fixture.service", func(Registration) error { return nil }); !errors.Is(err, ErrSelectionChanged) {
		t.Fatalf("drifted selection was trusted: %v", err)
	}
	updated, err := registry.Register(context.Background(), manifest, false)
	if err != nil || updated.Registration.Revision != 2 {
		t.Fatalf("explicit reselection = %#v, %v", updated, err)
	}
}

func TestProjectSelectionRemovalChecksOnlyProjectReference(t *testing.T) {
	root := privateRegistryDirectory(t)
	registry, err := NewProjectRegistry(root, ReferenceCheckerFunc(func(context.Context, string) error { return ErrPluginStillEnabled }))
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "plugin"), "fixture.service", "1.0.0", "")
	if _, err := registry.Register(context.Background(), manifest, false); err != nil {
		t.Fatal(err)
	}
	secondManifest, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "second"), "fixture.service", "2.0.0", "")
	if _, err := registry.Register(context.Background(), secondManifest, true); !errors.Is(err, ErrPluginStillEnabled) {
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
	document["format_version"] = 2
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
		Core: toolchain.Core{Source: "local", Version: "test", Commit: "test", BuildTime: "test",
			ExecutableSHA256: strings.Repeat("0", 64)},
		Plugins: map[string]toolchain.Plugin{},
	}
	if err := toolchain.Create(root, document); err != nil {
		t.Fatal(err)
	}
	return root
}

func noProjectReferences() ReferenceChecker {
	return ReferenceCheckerFunc(func(context.Context, string) error { return nil })
}

func writeRegistryTestManifest(t *testing.T, directory, pluginID, version, marker string) (string, string) {
	t.Helper()
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(directory, "fixture-service")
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
		"entrypoint":            map[string]any{"executable": "fixture-service", "arguments": []string{}},
		"startup_modes":         []string{"manual", "with_project"},
		"requested_permissions": []string{"service.publish"}, "operations": []any{},
		"resource_disclosures": map[string]any{"network": "none"},
	}
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(directory, "plugin.json")
	if err := os.WriteFile(manifest, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return manifest, executable
}
