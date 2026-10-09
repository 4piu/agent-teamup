//go:build linux

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/localruntime"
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
	if !config.OnDemand || config.FormatVersion != configFormatVersion || config.SendWaitTimeoutMS != defaultSendWaitTimeoutMS {
		t.Fatalf("default config = %#v", config)
	}
	config.OnDemand = false
	config.SendWaitTimeoutMS = 31000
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

func TestProjectConfigSendWaitTimeoutValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, value := range []string{"0", "-1", "null", "true", `"20000"`, "1.5", "1e4", "9223372036854775807"} {
		t.Run(value, func(t *testing.T) {
			data := []byte(`{"format_version":1,"on_demand":true,"send_wait_timeout_ms":` + value + `}`)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := readConfig(path); err == nil {
				t.Fatalf("invalid send budget accepted: %s", value)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != string(data) {
				t.Fatalf("invalid config modified: %q, %v", got, err)
			}
		})
	}
	if err := writeConfig(path, projectConfig{FormatVersion: configFormatVersion, SendWaitTimeoutMS: 0}); err == nil {
		t.Fatal("invalid send budget written")
	}
}

func TestProjectConfigOptionalSendWaitTimeoutDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"format_version":1,"on_demand":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := readConfig(path)
	if err != nil || config.SendWaitTimeoutMS != defaultSendWaitTimeoutMS || config.OnDemand {
		t.Fatalf("optional send budget = %#v, %v", config, err)
	}
}

func TestSetOnDemandPreservesSendWaitTimeout(t *testing.T) {
	selected, err := Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(selected.Root, ".teamup", "config.json")
	config, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	config.SendWaitTimeoutMS = 31000
	if err := writeConfig(path, config); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		if _, err := SetOnDemand(context.Background(), selected.Root, enabled); err != nil {
			t.Fatal(err)
		}
		got, err := readConfig(path)
		if err != nil || got.OnDemand != enabled || got.SendWaitTimeoutMS != config.SendWaitTimeoutMS {
			t.Fatalf("on-demand setter lost send budget: %#v, %v", got, err)
		}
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
	if _, err := readConfig(filepath.Join(paths.ConfigDir, "config.json")); err != nil {
		t.Fatal(err)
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
		FormatVersion: configFormatVersion, OnDemand: true, SendWaitTimeoutMS: 31000,
		Settings: &selectedSettings,
	}); err != nil {
		t.Fatal(err)
	}
	if err := server.initializeDomain(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.repository.ShutdownSessions(context.Background()); _ = server.store.Close() })
	if got := server.repository.SendWaitTimeout(); got != 31*time.Second {
		t.Fatalf("repository send wait = %s, want project setting 31s", got)
	}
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
