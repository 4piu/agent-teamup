package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestRegistryRegisterDoesNotExecuteAndUnregisterKeepsFiles(t *testing.T) {
	root := privateRegistryDirectory(t)
	registry, err := NewRegistry(root, noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	registry.now = func() time.Time { return time.Unix(1_700_000_000, 0).UTC() }
	pluginRoot := filepath.Join(t.TempDir(), "plugin")
	marker := filepath.Join(t.TempDir(), "started")
	manifestPath, executablePath := writeRegistryTestManifest(t, pluginRoot, "fixture.service", "1.0.0", marker)

	result, err := registry.Register(context.Background(), manifestPath, false)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed || result.Registration.PluginID != "fixture.service" || result.Registration.Revision != 1 {
		t.Fatalf("registration result = %#v", result)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("registration executed plugin; marker error = %v", err)
	}
	info, err := os.Stat(registry.Path())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("registry mode = %04o", info.Mode().Perm())
	}

	replayed, err := registry.Register(context.Background(), manifestPath, false)
	if err != nil {
		t.Fatal(err)
	}
	if replayed.Changed || replayed.Registration.Revision != 1 {
		t.Fatalf("idempotent registration = %#v", replayed)
	}
	listed, err := registry.List(context.Background())
	if err != nil || len(listed) != 1 || listed[0].ManifestPath != result.Registration.ManifestPath {
		t.Fatalf("list = %#v err=%v", listed, err)
	}
	removed, err := registry.Unregister(context.Background(), "fixture.service")
	if err != nil || removed.PluginID != "fixture.service" {
		t.Fatalf("unregister = %#v err=%v", removed, err)
	}
	for _, path := range []string{manifestPath, executablePath} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("unregister removed external file %s: %v", path, err)
		}
	}
}

func TestRegistryReplacementIsExplicit(t *testing.T) {
	registry, err := NewRegistry(privateRegistryDirectory(t), noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	first, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "one"), "fixture.service", "1.0.0", "")
	second, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "two"), "fixture.service", "2.0.0", "")
	if _, err := registry.Register(context.Background(), first, false); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Register(context.Background(), second, false); !errors.Is(err, ErrRegistrationConflict) {
		t.Fatalf("implicit replacement error = %v", err)
	}
	replaced, err := registry.Register(context.Background(), second, true)
	if err != nil {
		t.Fatal(err)
	}
	if !replaced.Changed || replaced.Registration.Revision != 2 || replaced.Registration.ObservedVersion != "2.0.0" {
		t.Fatalf("replacement = %#v", replaced)
	}
	if replaced.Registration.RegisteredAt.IsZero() || replaced.Registration.UpdatedAt.Before(replaced.Registration.RegisteredAt) {
		t.Fatalf("replacement timestamps = %#v", replaced.Registration)
	}
}

func TestRegistryIgnoresManifestSetOrdering(t *testing.T) {
	registry, err := NewRegistry(privateRegistryDirectory(t), noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "plugin"), "fixture.service", "1.0.0", "")
	var document map[string]any
	data, err := os.ReadFile(manifest)
	if err != nil || json.Unmarshal(data, &document) != nil {
		t.Fatalf("read fixture manifest: %v", err)
	}
	document["requested_permissions"] = []string{"room.read", "service.publish"}
	data, _ = json.Marshal(document)
	if err := os.WriteFile(manifest, data, 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := registry.Register(context.Background(), manifest, false)
	if err != nil {
		t.Fatal(err)
	}
	document["startup_modes"] = []string{"with_project", "manual"}
	document["requested_permissions"] = []string{"service.publish", "room.read"}
	data, _ = json.Marshal(document)
	if err := os.WriteFile(manifest, data, 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := registry.Register(context.Background(), manifest, false)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Changed || second.Changed || second.Registration.Revision != first.Registration.Revision {
		t.Fatalf("semantic replay changed registration: first=%#v second=%#v", first, second)
	}
}

func TestRegistryKeepsFutureProtocolObservationReadable(t *testing.T) {
	registry, err := NewRegistry(privateRegistryDirectory(t), noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "plugin"), "fixture.service", "1.0.0", "")
	if _, err := registry.Register(context.Background(), manifest, false); err != nil {
		t.Fatal(err)
	}
	document, err := registry.read()
	if err != nil {
		t.Fatal(err)
	}
	document.Registrations[0].Protocol = ProtocolRange{Min: 999, Max: 999}
	if err := registry.write(document); err != nil {
		t.Fatal(err)
	}
	listed, err := registry.List(context.Background())
	if err != nil || len(listed) != 1 || listed[0].Protocol.Min != 999 {
		t.Fatalf("future observation list=%#v err=%v", listed, err)
	}
}

func TestRegistryConcurrentDistinctRegistrationsDoNotLoseUpdates(t *testing.T) {
	registry, err := NewRegistry(privateRegistryDirectory(t), noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	const count = 16
	paths := make([]string, count)
	for index := range paths {
		paths[index], _ = writeRegistryTestManifest(t, filepath.Join(t.TempDir(), fmt.Sprintf("plugin-%02d", index)),
			fmt.Sprintf("fixture.service.%02d", index), "1.0.0", "")
	}
	var wait sync.WaitGroup
	errorsSeen := make(chan error, count)
	for _, path := range paths {
		wait.Add(1)
		go func() {
			defer wait.Done()
			_, err := registry.Register(context.Background(), path, false)
			errorsSeen <- err
		}()
	}
	wait.Wait()
	close(errorsSeen)
	for err := range errorsSeen {
		if err != nil {
			t.Fatal(err)
		}
	}
	listed, err := registry.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != count {
		t.Fatalf("registration count = %d, want %d", len(listed), count)
	}
	for index := 1; index < len(listed); index++ {
		if listed[index-1].PluginID >= listed[index].PluginID {
			t.Fatalf("registrations are not sorted: %#v", listed)
		}
	}
}

func TestRegistryRejectsUnsafeAndMalformedState(t *testing.T) {
	root := privateRegistryDirectory(t)
	registry, err := NewRegistry(root, noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registry.Path(), []byte(`{"format_version":1,"format_version":1,"registrations":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.List(context.Background()); err == nil {
		t.Fatal("duplicate registry field was accepted")
	}
	if err := os.Chmod(registry.Path(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.List(context.Background()); err == nil {
		t.Fatal("public registry mode was accepted")
	}
}

func TestOpenUserRegistryUsesXDGConfigHome(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	registry, err := OpenUserRegistry()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "config", "teamup", "plugins.json")
	if registry.Path() != want {
		t.Fatalf("registry path = %q, want %q", registry.Path(), want)
	}
}

func TestRegistryUnregisterRequiresReferenceProof(t *testing.T) {
	root := privateRegistryDirectory(t)
	registry, err := NewRegistry(root, ReferenceCheckerFunc(func(context.Context, string) error {
		return ErrPluginStillEnabled
	}))
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "plugin"), "fixture.service", "1.0.0", "")
	if _, err := registry.Register(context.Background(), manifest, false); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Unregister(context.Background(), "fixture.service"); !errors.Is(err, ErrPluginStillEnabled) {
		t.Fatalf("unregister reference error = %v", err)
	}
	if _, err := registry.Get(context.Background(), "fixture.service"); err != nil {
		t.Fatalf("blocked unregister removed registration: %v", err)
	}
}

func TestUserRegistryScansProjectPluginReferences(t *testing.T) {
	root := t.TempDir()
	configRoot := filepath.Join(root, "config")
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	registry, err := OpenUserRegistry()
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "plugin"), "fixture.service", "1.0.0", "")
	if _, err := registry.Register(context.Background(), manifest, false); err != nil {
		t.Fatal(err)
	}
	projectDirectory := filepath.Join(configRoot, "teamup", "projects", "prj_fixture")
	if err := os.MkdirAll(projectDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	config := []byte(`{"format_version":1,"on_demand":true,"plugins":[{"plugin_id":"fixture.service"}]}`)
	if err := os.WriteFile(filepath.Join(projectDirectory, "config.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Unregister(context.Background(), "fixture.service"); !errors.Is(err, ErrPluginStillEnabled) {
		t.Fatalf("enabled project reference was not enforced: %v", err)
	}
}

func privateRegistryDirectory(t *testing.T) string {
	t.Helper()
	directory := filepath.Join(t.TempDir(), "teamup")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	return directory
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
		"plugin_version": version, "protocol": map[string]any{"min": 1, "max": 1},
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
