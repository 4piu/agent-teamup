//go:build linux

package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestProjectConfigDefaultAndPersistence(t *testing.T) {
	state := filepath.Join(t.TempDir(), ".teamup")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(state, "config.json")
	config, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !config.OnDemand || config.FormatVersion != configFormatVersion {
		t.Fatalf("default config = %#v", config)
	}
	config.OnDemand = false
	if err := writeConfig(path, config); err != nil {
		t.Fatal(err)
	}
	got, err := readConfig(path)
	if err != nil || !reflect.DeepEqual(got, config) {
		t.Fatalf("config = %#v, want %#v, err=%v", got, config, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("config metadata = %v, %v", info, err)
	}
}

func TestOfflineStatusDoesNotInventLifecycleValues(t *testing.T) {
	for _, test := range []struct {
		name     string
		contents *string
		mode     os.FileMode
		wantErr  string
		wantOn   bool
	}{
		{name: "missing defaults", wantOn: true},
		{name: "room field invalid is isolated", contents: stringPointer(`{"format_version":1,"on_demand":false,"max_message_bytes":"bad"}`), mode: 0o600},
		{name: "on demand invalid", contents: stringPointer(`{"format_version":1,"on_demand":"bad"}`), mode: 0o600, wantErr: "cannot unmarshal string into Go value of type bool"},
		{name: "other lifecycle field invalid is isolated", contents: stringPointer(`{"format_version":1,"on_demand":false,"agents_after_server_restart":4,"dormant_probe_interval_ms":"bad"}`), mode: 0o600},
		{name: "malformed", contents: stringPointer(`{"format_version":1,"on_demand":false`), mode: 0o600, wantErr: "unexpected end"},
		{name: "unreadable", contents: stringPointer(`{"format_version":1,"on_demand":false}`), mode: 0o000, wantErr: "open project config: permission denied"},
	} {
		t.Run(test.name, func(t *testing.T) {
			selected, err := project.Init(context.Background(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(selected.Root, ".teamup", "config.json")
			if test.contents != nil {
				if err := os.WriteFile(path, []byte(*test.contents), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, test.mode); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
			}
			status, err := GetStatus(context.Background(), selected.Root)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("GetStatus error = %v, want %q", err, test.wantErr)
				}
				return
			}
			if err != nil || status.OnDemand != test.wantOn {
				t.Fatalf("GetStatus = %#v, %v; want on_demand=%t", status, err, test.wantOn)
			}
		})
	}
}

func TestSavedLifecycleProjectionKeepsRequiredAndOptionalSemantics(t *testing.T) {
	defaults := settings.Defaults()
	for _, test := range []struct {
		name        string
		contents    string
		wantOn      any
		wantDormant any
		wantAgents  any
	}{
		{name: "required on demand absent", contents: `{"format_version":1}`, wantDormant: defaults.DormantProbeIntervalMS, wantAgents: string(plugins.DefaultAgentsAfterServerRestart)},
		{name: "optional fields absent", contents: `{"format_version":1,"on_demand":false}`, wantOn: false, wantDormant: defaults.DormantProbeIntervalMS, wantAgents: string(plugins.DefaultAgentsAfterServerRestart)},
		{name: "baseline null semantics", contents: `{"format_version":1,"on_demand":null,"dormant_probe_interval_ms":null,"agents_after_server_restart":null}`, wantOn: false},
		{name: "wrong types stay unknown", contents: `{"format_version":1,"on_demand":"yes","dormant_probe_interval_ms":"fast","agents_after_server_restart":4}`},
		{name: "invalid optional values stay unknown", contents: `{"format_version":1,"on_demand":true,"dormant_probe_interval_ms":0,"agents_after_server_restart":"sometimes"}`, wantOn: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := decodeLifecycleProjection([]byte(test.contents))
			if err != nil {
				t.Fatal(err)
			}
			if got["on_demand"] != test.wantOn || got["dormant_probe_interval_ms"] != test.wantDormant || got["agents_after_server_restart"] != test.wantAgents {
				t.Fatalf("projection = %#v, want on=%#v dormant=%#v agents=%#v", got, test.wantOn, test.wantDormant, test.wantAgents)
			}
		})
	}
}

func TestMissingRequiredOnDemandIsInvalidEverywhere(t *testing.T) {
	selected, err := project.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(selected.Root, ".teamup", "config.json")
	if err := os.WriteFile(path, []byte(`{"format_version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfig(path); err == nil || err.Error() != "invalid project config version or fields" {
		t.Fatalf("strict read error = %v", err)
	}
	if _, err := GetStatus(context.Background(), selected.Root); err == nil || err.Error() != "invalid project config version or fields" {
		t.Fatalf("status error = %v", err)
	}
	state, err := SavedProjectSettings(context.Background(), selected.Root)
	if err != nil {
		t.Fatal(err)
	}
	if state.State != "invalid" || state.Lifecycle["on_demand"] != nil {
		t.Fatalf("saved projection = %#v", state)
	}
}

func stringPointer(value string) *string { return &value }

// The send wait is gone with the mailbox model (P2 M1). A config that still
// names it is refused, so the owner removes the line at the manual cutover.
func TestProjectConfigRejectsRemovedSendWaitTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	data := []byte(`{"format_version":1,"on_demand":true,"send_wait_timeout_ms":20000}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfig(path); err == nil || !strings.Contains(err.Error(), "send_wait_timeout_ms") {
		t.Fatalf("removed field accepted: %v", err)
	}
}

func TestInitCreatesProjectLocalRuntimeStateWithoutXDG(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(t.TempDir(), "legacy")
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		t.Setenv(name, legacy)
	}
	selected, err := Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if paths.ConfigDir != filepath.Join(selected.Root, ".teamup") || paths.DataDir != filepath.Join(selected.Root, ".teamup", "data") || paths.RuntimeDir != filepath.Join(selected.Root, ".teamup", "run") {
		t.Fatalf("runtime state escaped project: %#v", paths)
	}
	configPath := filepath.Join(paths.ConfigDir, "config.json")
	if _, err := readConfig(configPath); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	encodedDefaults, err := json.Marshal(settings.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	var defaultFields map[string]json.RawMessage
	if err := json.Unmarshal(encodedDefaults, &defaultFields); err != nil {
		t.Fatal(err)
	}
	for name, want := range defaultFields {
		got, ok := document[name]
		if !ok || string(got) != string(want) {
			t.Errorf("generated config %s = %s, want explicit default %s", name, got, want)
		}
	}
	wantRestart, err := json.Marshal(plugins.DefaultAgentsAfterServerRestart)
	if err != nil {
		t.Fatal(err)
	}
	if got := document["agents_after_server_restart"]; string(got) != string(wantRestart) {
		t.Errorf("generated config agents_after_server_restart = %s, want %s", got, wantRestart)
	}
	if _, err := os.Lstat(legacy); !os.IsNotExist(err) {
		t.Fatalf("XDG state created: %v", err)
	}
}

func TestInitRejectsUnsupportedProjectConfigWithoutReset(t *testing.T) {
	root := t.TempDir()
	selected, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(selected.Root, ".teamup", "config.json")
	unsupported := []byte(`{"format_version":2,"on_demand":true}`)
	if err := os.WriteFile(path, unsupported, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(context.Background(), root); err == nil {
		t.Fatal("unsupported config was reset")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(unsupported) {
		t.Fatalf("unsupported config changed: %q, %v", got, err)
	}
}

func TestProjectConfigRejectsRemovedAllowlistAndMalformedFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, contents := range []string{
		`{"format_version":1,"on_demand":true,"extra":1}`,
		`{"format_version":1,"on_demand":true,"on_demand":false}`,
		`{"format_version":1,"on_demand":true} {}`,
		`{"format_version":1,"on_demand":true,"agent_adapters":[]}`,
	} {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readConfig(path); err == nil {
			t.Fatalf("invalid config accepted: %s", contents)
		}
	}
}

func TestRuntimeDomainAdmitsUnlistedBYOCAdapter(t *testing.T) {
	root := t.TempDir()
	selected, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Create(selected.Root, toolchain.Document{FormatVersion: 1, Platform: toolchain.Platform, Core: toolchain.Core{Source: "local", Version: "test", Commit: "test", BuildTime: "test", ExecutableSHA256: strings.Repeat("0", 64)}}); err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	server := &childServer{projectRoot: selected.Root, projectID: selected.Binding.ProjectID, nonce: "runtime-config-test", socketPath: paths.SocketPath, lockPath: paths.LifecycleLock, descriptorPath: paths.DescriptorPath}
	selectedSettings := settings.Defaults()
	selectedSettings.OperationQueueCapacity = 4
	selectedSettings.JobsRunningPerOwner = 23
	if err := writeConfig(filepath.Join(paths.ConfigDir, "config.json"), projectConfig{
		FormatVersion: configFormatVersion, OnDemand: true,
		Settings: &selectedSettings,
	}); err != nil {
		t.Fatal(err)
	}
	if err := server.initializeDomain(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.repository.ShutdownSessions(context.Background()); _ = server.store.Close() })
	if server.repository.Settings() != selectedSettings || server.plugins.Settings() != selectedSettings {
		t.Fatalf("project settings did not reach both repositories: chat=%+v plugins=%+v", server.repository.Settings(), server.plugins.Settings())
	}
	request := httpapi.AgentBootstrapRequest{AdapterID: "teamup.codex", AdapterVersion: "1", SubjectNamespace: "codex", SubjectValue: "thread-one"}
	if err := server.agentBootstrap.AuthorizeAgentBootstrap(context.Background(), request); err != nil {
		t.Fatalf("BYOC admission = %v", err)
	}
	request.AdapterVersion = "2"
	if err := server.agentBootstrap.AuthorizeAgentBootstrap(context.Background(), request); err != nil {
		t.Fatalf("diagnostic version gated BYOC admission: %v", err)
	}
}

func TestSelectedLifecycleDefaults(t *testing.T) {
	if DefaultIdleGrace != 30*time.Second {
		t.Fatalf("idle grace = %s", DefaultIdleGrace)
	}
}

func TestPrivateConfigTreeRejectsExistingUnsafeDirectory(t *testing.T) {
	root := t.TempDir()
	teamup := filepath.Join(root, ".teamup")
	if err := os.Mkdir(teamup, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateTree(teamup); err == nil {
		t.Fatal("unsafe existing Teamup directory was silently chmodded")
	}
	info, err := os.Stat(teamup)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("unsafe directory changed: %v, %v", info, err)
	}
}
