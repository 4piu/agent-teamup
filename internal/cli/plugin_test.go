package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestPluginSelectionCLIIsProjectLocalAndDoesNotExecute(t *testing.T) {
	root := t.TempDir()
	withCLIPluginProject(t, root)
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	pluginDirectory := filepath.Join(root, "plugin")
	if err := os.MkdirAll(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "started")
	executable := filepath.Join(pluginDirectory, "fixture")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nprintf 'started\\n' > '"+marker+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(pluginDirectory, "plugin.json")
	writeCLIPluginManifest(t, manifest, "fixture.service", "fixture")

	var stdout, stderr bytes.Buffer
	code := Run([]string{"plugin", "select", manifest, "--json"}, os.Getenv, &stdout, &stderr)
	if code != ExitOK || stderr.Len() != 0 {
		t.Fatalf("register exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("register executed plugin; marker error = %v", err)
	}
	var registered map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &registered); err != nil {
		t.Fatal(err)
	}
	if registered["operation"] != "plugin.select" || registered["outcome"] != "succeeded" || registered["changed"] != true {
		t.Fatalf("register JSON = %#v", registered)
	}

	stdout.Reset()
	stderr.Reset()
	code = Run([]string{"plugin", "list", "--json"}, os.Getenv, &stdout, &stderr)
	if code != ExitOK || !strings.Contains(stdout.String(), "fixture.service") || !strings.Contains(stdout.String(), manifest) {
		t.Fatalf("list exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = Run([]string{"plugin", "remove", "fixture.service", "--json"}, os.Getenv, &stdout, &stderr)
	if code != ExitOK || !strings.Contains(stdout.String(), "plugin.remove") {
		t.Fatalf("unregister exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	for _, path := range []string{manifest, executable} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("unregister removed external file %s: %v", path, err)
		}
	}
}

func TestPluginUsageDoesNotCreateRegistry(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config")
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", config)
	var stdout, stderr bytes.Buffer
	code := Run([]string{"plugin", "unknown"}, os.Getenv, &stdout, &stderr)
	if code != ExitUsage || stdout.Len() != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(filepath.Join(config, "teamup")); !os.IsNotExist(err) {
		t.Fatalf("usage error created registry directory: %v", err)
	}
}

func TestProjectPluginCommandGrammar(t *testing.T) {
	pluginID, jsonOutput, err := parsePluginSingle([]string{"fixture.service", "--json"}, "usage")
	if err != nil || pluginID != "fixture.service" || !jsonOutput {
		t.Fatalf("parsed id=%q json=%t err=%v", pluginID, jsonOutput, err)
	}
	for _, arguments := range [][]string{
		{}, {"--json"}, {"fixture.service", "--startup", "manual"},
		{"fixture.service", "--config", "missing"}, {"fixture.service", "--json", "--json"},
	} {
		if _, _, err := parsePluginSingle(arguments, "usage"); err == nil {
			t.Fatalf("invalid enable arguments accepted: %v", arguments)
		}
	}
	if id, jsonOutput, err := parsePluginDisable([]string{"teamup.session-manager", "--yes", "--json"}); err != nil || id != "teamup.session-manager" || !jsonOutput {
		t.Fatalf("disable grammar = %q %t %v", id, jsonOutput, err)
	}
	if _, _, err := parsePluginDisable([]string{"fixture.service", "--yes"}); err == nil {
		t.Fatal("--yes for an ordinary plugin was accepted")
	}
	if value, jsonOutput, err := parsePluginOptional([]string{"fixture.service", "--json"}, "usage"); err != nil || value != "fixture.service" || !jsonOutput {
		t.Fatalf("optional parse value=%q json=%t err=%v", value, jsonOutput, err)
	}
	if _, _, err := parsePluginOptional([]string{"one", "two"}, "usage"); err == nil {
		t.Fatal("multiple status IDs were accepted")
	}
}

func TestProjectPluginHumanOutputLabelsApprovedPermissionsAndDisclosures(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := writeProjectPluginHuman(&stdout, &stderr, "enable", map[string]any{"plugin": map[string]any{
		"plugin_id": "fixture.service", "state": "inactive", "enablement_revision": float64(1),
		"manifest_path": "/plugin/manifest.json", "observed_version": "1.0.0", "enabled": true,
		"runtime_state": "exited", "service_availability": "unavailable", "last_failure": "setup required",
		"requested_permissions": []any{"service.publish"}, "approved_permissions": []any{"service.publish"},
		"effective_permissions": []any{"service.publish"}, "resource_disclosures": map[string]any{"network": "local"},
		"requested_managed_adapters": []any{map[string]any{"adapter_id": "codex", "adapter_version": "1", "subject_namespace": "thread"}},
	}})
	if code != ExitOK || stderr.Len() != 0 ||
		!strings.Contains(stdout.String(), "Approved Teamup permissions: service.publish") ||
		!strings.Contains(stdout.String(), "Resource disclosures (informational):") ||
		!strings.Contains(stdout.String(), "Enabled: true") || !strings.Contains(stdout.String(), "Service availability: unavailable") ||
		!strings.Contains(stdout.String(), "Last service failure: setup required") ||
		!strings.Contains(stdout.String(), "Requested managed adapters: codex/1/thread") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestSessionManagerDisableRequiresExplicitConfirmation(t *testing.T) {
	var output, diagnostic bytes.Buffer
	if pluginDisableConfirmed([]string{"teamup.session-manager"}, strings.NewReader("yes\n"), &output, &diagnostic) {
		t.Fatal("non-interactive input was treated as an interactive confirmation")
	}
	if !pluginDisableConfirmed([]string{"teamup.session-manager", "--yes"}, strings.NewReader(""), &output, &diagnostic) {
		t.Fatal("explicit --yes was rejected")
	}
}

func TestPluginJSONDiagnosticsAreStructuredAndRedacted(t *testing.T) {
	root := t.TempDir()
	withCLIPluginProject(t, root)
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	secretDirectory := filepath.Join(root, "secret-manifest-location")
	if err := os.Mkdir(secretDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	invalidManifest := filepath.Join(secretDirectory, "plugin.json")
	if err := os.WriteFile(invalidManifest, []byte(`{"plugin_id":"broken"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	assertPluginJSONError(t, []string{"plugin", "select", invalidManifest, "--json"}, ExitFailure, "invalid_manifest", secretDirectory)
	assertPluginJSONError(t, []string{"plugin", "remove", "missing.plugin", "--json"}, ExitFailure, "not_found", "")
	assertPluginJSONError(t, []string{"plugin", "list", "--json", "--json"}, ExitUsage, "usage_error", "")
}

func TestPluginJSONSelectionConflict(t *testing.T) {
	root := t.TempDir()
	withCLIPluginProject(t, root)
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	firstDirectory := filepath.Join(root, "first")
	secondDirectory := filepath.Join(root, "second")
	if err := os.Mkdir(firstDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(secondDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(firstDirectory, "plugin.json")
	second := filepath.Join(secondDirectory, "plugin.json")
	writeCLIPluginExecutable(t, firstDirectory, "fixture")
	writeCLIPluginExecutable(t, secondDirectory, "fixture")
	writeCLIPluginManifest(t, first, "fixture.service", "fixture")
	writeCLIPluginManifest(t, second, "fixture.service", "fixture")
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"plugin", "select", first}, os.Getenv, &stdout, &stderr); code != ExitOK {
		t.Fatalf("initial register exit=%d stderr=%q", code, stderr.String())
	}
	assertPluginJSONError(t, []string{"plugin", "select", second, "--json"}, ExitFailure, "selection_conflict", secondDirectory)
}

func withCLIPluginProject(t *testing.T, root string) {
	t.Helper()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Create(root, toolchain.Document{
		FormatVersion: toolchain.FormatVersion,
		Platform:      toolchain.Platform,
		Core: toolchain.Core{
			Source: "local", Version: "dev", Commit: "unknown", BuildTime: "unknown",
			ExecutableSHA256: strings.Repeat("a", 64),
		},
	}); err != nil {
		t.Fatal(err)
	}
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous) })
}

func assertPluginJSONError(t *testing.T, args []string, wantExit int, wantCode, redacted string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(args, os.Getenv, &stdout, &stderr)
	if code != wantExit || stdout.Len() != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(stderr.Bytes(), &envelope); err != nil {
		t.Fatalf("diagnostic is not JSON: %v; %q", err, stderr.String())
	}
	if envelope.Error.Code != wantCode || envelope.Error.Message == "" {
		t.Fatalf("diagnostic = %#v", envelope)
	}
	if redacted != "" && strings.Contains(stderr.String(), redacted) {
		t.Fatalf("diagnostic leaked %q: %s", redacted, stderr.String())
	}
}

func writeCLIPluginExecutable(t *testing.T, directory, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, name), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func writeCLIPluginManifest(t *testing.T, path, pluginID, executable string) {
	t.Helper()
	document := map[string]any{
		"manifest_version": 2, "plugin_id": pluginID, "component_kind": "service",
		"display_name": "Fixture Service", "plugin_version": "1.0.0",
		"protocol":              map[string]any{"min": 2, "max": 2},
		"entrypoint":            map[string]any{"executable": executable, "arguments": []string{}},
		"startup_modes":         []string{"manual", "with_project"},
		"requested_permissions": []string{"service.publish"}, "operations": []any{},
		"managed_adapters": []any{},
	}
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
