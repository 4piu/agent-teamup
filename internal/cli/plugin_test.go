package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugins/webserver"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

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

func TestPluginRunIsNotACommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"plugin", "run", "fixture.client"}, os.Getenv, &stdout, &stderr); code != ExitUsage || stdout.Len() != 0 || !strings.Contains(stderr.String(), "unknown plugin command") {
		t.Fatalf("plugin run exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run([]string{"help", "plugin", "run"}, os.Getenv, &stdout, &stderr); code != ExitUsage || stdout.Len() != 0 {
		t.Fatalf("help plugin run exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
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

func TestProjectPluginHumanOutputLabelsManagedAdaptersAndDisclosures(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := writeProjectPluginHuman(&stdout, &stderr, "enable", map[string]any{"plugin": map[string]any{
		"plugin_id": "fixture.service", "state": "inactive", "enablement_revision": float64(1),
		"manifest_path": "/plugin/manifest.json", "observed_version": "1.0.0", "enabled": true,
		"runtime_state": "exited", "service_availability": "unavailable", "last_failure": "setup required",
		"resource_disclosures": map[string]any{"network": "local"},
		"managed_adapters":     []any{map[string]any{"adapter_id": "codex", "adapter_version": "1", "subject_namespace": "thread"}},
	}})
	if code != ExitOK || stderr.Len() != 0 ||
		!strings.Contains(stdout.String(), "Resource disclosures (informational):") ||
		!strings.Contains(stdout.String(), "Enabled: true") || !strings.Contains(stdout.String(), "Service availability: unavailable") ||
		!strings.Contains(stdout.String(), "Last service failure: setup required") ||
		!strings.Contains(stdout.String(), "Managed apps: codex/1/thread") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestProjectPluginHumanOutputDistinguishesBundleStates(t *testing.T) {
	plugin := map[string]any{
		"plugin_id": "fixture.service", "state": "inactive", "enablement_revision": float64(2),
		"observed_version": "2.0.0", "manifest_path": "/new/manifest.json",
		"pinned_version": "1.0.0", "pinned_manifest_path": "/old/manifest.json",
		"runtime_state": "exited", "restart_needed": true, "enabled": true,
	}
	var stdout, stderr bytes.Buffer
	if code := writeProjectPluginHuman(&stdout, &stderr, "status", map[string]any{"plugin": plugin}); code != ExitOK {
		t.Fatalf("status exit=%d stderr=%q", code, stderr.String())
	}
	for _, expected := range []string{
		"Selected bundle: 2.0.0", "Selected manifest: /new/manifest.json",
		"Launched bundle: 1.0.0", "Launched manifest: /old/manifest.json",
		"Running bundle: none", "Runtime: exited", "State: Enabled · Stopped",
		"Update installed: `teamup plugin restart fixture.service` applies the selected bundle.",
	} {
		if !strings.Contains(stdout.String(), expected) {
			t.Fatalf("missing %q in %q", expected, stdout.String())
		}
	}
	stdout.Reset()
	if code := writeProjectPluginHuman(&stdout, &stderr, "status", map[string]any{"plugins": []any{plugin}}); code != ExitOK ||
		!strings.Contains(stdout.String(), "fixture.service\tEnabled · Stopped\t2.0.0\trestart needed") {
		t.Fatalf("list exit=%d output=%q diagnostic=%q", code, stdout.String(), stderr.String())
	}
	plugin["runtime_state"], plugin["runtime_reason"] = "stopping", "stop_unconfirmed"
	stdout.Reset()
	if code := writeProjectPluginHuman(&stdout, &stderr, "status", map[string]any{"plugin": plugin}); code != ExitOK ||
		!strings.Contains(stdout.String(), "Runtime: stopping (stop_unconfirmed)") ||
		!strings.Contains(stdout.String(), "nothing was started in its place") {
		t.Fatalf("unconfirmed stop output=%q", stdout.String())
	}
	stdout.Reset()
	if code := writeProjectPluginHuman(&stdout, &stderr, "status", map[string]any{"plugins": []any{plugin}}); code != ExitOK ||
		!strings.Contains(stdout.String(), "Stopping — the old process isn't confirmed gone, so nothing was started") ||
		strings.Contains(stdout.String(), "stopped after a problem") {
		t.Fatalf("unconfirmed stop list output=%q", stdout.String())
	}
}

func TestSessionManagerDisableRequiresExplicitConfirmation(t *testing.T) {
	var output bytes.Buffer
	if pluginDisableConfirmed([]string{"teamup.session-manager"}, strings.NewReader("yes\n"), &output) {
		t.Fatal("non-interactive input was treated as an interactive confirmation")
	}
	if !pluginDisableConfirmed([]string{"teamup.session-manager", "--yes"}, strings.NewReader(""), &output) {
		t.Fatal("explicit --yes was rejected")
	}
}

func TestPluginJSONDiagnosticsAreStructuredAndRedacted(t *testing.T) {
	root := t.TempDir()
	withCLIPluginProject(t, root)
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	assertPluginJSONError(t, []string{"plugin", "select", "--json"}, ExitUsage, "usage_error", "")
	assertPluginJSONError(t, []string{"plugin", "remove", "missing.plugin", "--json"}, ExitFailure, "not_found", "")
	assertPluginJSONError(t, []string{"plugin", "list", "--json", "--json"}, ExitUsage, "usage_error", "")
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
			Source: "local", SourceRef: filepath.Join(root, "fixture", "local"), Version: "dev", Commit: "unknown", BuildTime: "unknown",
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

func TestPluginStatusShowsWebListener(t *testing.T) {
	t.Chdir(t.TempDir())
	selected, err := project.Init(t.Context(), ".")
	if err != nil {
		t.Fatal(err)
	}
	directory := webserver.DataDirectory(selected.Root)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDirectory := directory
	if runtime.GOOS == "windows" {
		lockDirectory, err = localruntime.PrepareProjectLocks(selected.Root, selected.Binding.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
	}
	lock, err := localruntime.TryAcquireLifecycleLock(filepath.Join(lockDirectory, "webui-server.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	statusLock, err := webserver.AcquireStatusLock(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	defer statusLock.Release()

	now := time.Now()
	const listen = "0.0.0.0:42353"
	if err := webserver.WriteStatus(directory, webserver.Document{
		FormatVersion: 1, PID: os.Getpid(), Listen: listen, Address: "http://127.0.0.1:42353/", StartedAt: now,
		Pairing: webserver.Pairing{State: "locked", Until: now.Add(time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}

	plugin := map[string]any{"plugin_id": "teamup.webui", "component_kind": "client"}
	var stdout, stderr bytes.Buffer
	list := map[string]any{"plugins": []any{plugin}}
	if code := writeProjectPluginHuman(&stdout, &stderr, "status", list); code != ExitOK ||
		stdout.String() != "teamup.webui\tRunning on "+listen+"\tnone\n" {
		t.Errorf("list: exit %d, output %q, diagnostic %q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	detail := map[string]any{"plugin": plugin}
	if code := writeProjectPluginHuman(&stdout, &stderr, "status", detail); code != ExitOK ||
		!strings.Contains(stdout.String(), "State: Running on "+listen+"\n") {
		t.Errorf("detail: exit %d, output %q, diagnostic %q", code, stdout.String(), stderr.String())
	}
}

func TestPluginStatusShowsPlainAvailability(t *testing.T) {
	for _, tc := range []struct {
		raw, state string
	}{
		{"", "Enabled · Running"},
		{"ready", "Enabled · Running"},
		{"awaiting_health", "Enabled · Running, starting"},
		{"not_ready", "Enabled · Running, not ready"},
		{"offline", "Enabled · Running, offline"},
		{"stale", "Enabled · Running, not answering"},
		{"future_state", "Enabled · Running, status unknown"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			plugin := map[string]any{
				"plugin_id": "fixture.service", "enabled": true, "runtime_state": "running",
				"service_availability": tc.raw,
			}
			var stdout, stderr bytes.Buffer
			list := map[string]any{"plugins": []any{plugin}}
			if code := writeProjectPluginHuman(&stdout, &stderr, "status", list); code != ExitOK ||
				stdout.String() != "fixture.service\t"+tc.state+"\tnone\n" {
				t.Errorf("list: exit %d, output %q, diagnostic %q", code, stdout.String(), stderr.String())
			}
			stdout.Reset()
			detail := map[string]any{"plugin": plugin}
			if code := writeProjectPluginHuman(&stdout, &stderr, "status", detail); code != ExitOK ||
				!strings.Contains(stdout.String(), "State: "+tc.state+"\n") {
				t.Errorf("detail: exit %d, output %q, diagnostic %q", code, stdout.String(), stderr.String())
			}
			if tc.raw == "" && strings.Contains(stdout.String(), "Service availability:") {
				t.Errorf("unexpected service availability line in %q", stdout.String())
			}
			if tc.raw != "" && !strings.Contains(stdout.String(), "Service availability: "+tc.raw+"\n") {
				t.Errorf("missing raw service availability %q in %q", tc.raw, stdout.String())
			}
		})
	}
}

func TestPluginStatusKeepsStopCodesInDetail(t *testing.T) {
	plugin := map[string]any{
		"plugin_id": "fixture.service", "enabled": true, "runtime_state": "exited",
		"runtime_reason": "unexpected_process_exit", "last_failure": "start_failure",
		"restart_needed": true,
	}
	var stdout, stderr bytes.Buffer
	list := map[string]any{"plugins": []any{plugin}}
	const line = "fixture.service\tEnabled · Stopped\tnone\trestart needed\tstopped after a problem\n"
	if code := writeProjectPluginHuman(&stdout, &stderr, "status", list); code != ExitOK || stdout.String() != line {
		t.Errorf("list: exit %d, output %q, diagnostic %q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	detail := map[string]any{"plugin": plugin}
	if code := writeProjectPluginHuman(&stdout, &stderr, "status", detail); code != ExitOK {
		t.Fatalf("detail: exit %d, diagnostic %q", code, stderr.String())
	}
	for _, want := range []string{"State: Enabled · Stopped\n", "Runtime: exited (unexpected_process_exit)\n", "Last service failure: start_failure\n"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("detail missing %q in %q", want, stdout.String())
		}
	}
}
