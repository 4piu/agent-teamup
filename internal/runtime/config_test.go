//go:build linux

package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/localruntime"
)

func TestProjectConfigDefaultAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "teamup", "projects", "prj_test", "config.json")
	config, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !config.OnDemand || config.FormatVersion != configFormatVersion || config.AgentAdapters == nil || len(config.AgentAdapters) != 0 {
		t.Fatalf("default config = %#v", config)
	}
	config.OnDemand = false
	config.AgentAdapters = []httpapi.AgentAdapterPermission{{
		AdapterID: "teamup.codex", AdapterVersion: "1", SubjectNamespace: "codex/thread-v1",
	}}
	if err := writeConfig(path, config); err != nil {
		t.Fatal(err)
	}
	got, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, config) {
		t.Fatalf("config = %#v, want %#v", got, config)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %04o", info.Mode().Perm())
	}
}

func TestProjectConfigIsStrict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, contents := range []string{
		`{"format_version":1,"on_demand":true,"extra":1}`,
		`{"format_version":1,"on_demand":true,"on_demand":false}`,
		`{"format_version":1,"on_demand":true} {}`,
		`{"format_version":1,"on_demand":true,"agent_adapters":null}`,
		`{"format_version":1,"on_demand":true,"agent_adapters":[null]}`,
		`{"format_version":1,"on_demand":true,"agent_adapters":[{"adapter_id":"teamup.codex","adapter_version":"1","subject_namespace":"codex/thread-v1","extra":true}]}`,
		`{"format_version":1,"on_demand":true,"agent_adapters":[{"adapter_id":"teamup.codex","adapter_id":"other.adapter","adapter_version":"1","subject_namespace":"codex/thread-v1"}]}`,
		`{"format_version":1,"on_demand":true,"agent_adapters":[{"adapter_id":"teamup.codex","adapter_version":"1","subject_namespace":"codex/thread-v1"},{"adapter_id":"teamup.codex","adapter_version":"1","subject_namespace":"codex/thread-v1"}]}`,
		`{"format_version":1,"on_demand":true,"agent_adapters":[{"adapter_id":"teamup.*","adapter_version":"1","subject_namespace":"codex/thread-v1"}]}`,
		`{"format_version":1,"on_demand":true,"agent_adapters":[{"adapter_id":"teamup.codex","adapter_version":"1"}]}`,
	} {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readConfig(path); err == nil {
			t.Fatalf("invalid config accepted: %s", contents)
		}
	}
}

func TestLegacyProjectConfigDefaultsToEmptyAdapterAllowlist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"format_version":1,"on_demand":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if config.OnDemand || config.AgentAdapters == nil || len(config.AgentAdapters) != 0 {
		t.Fatalf("legacy config = %#v", config)
	}
}

func TestInspectAgentAdapterAuthorizationIsReadOnlyAndRedacted(t *testing.T) {
	root := t.TempDir()
	configRoot := filepath.Join(root, "config")
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	permission := httpapi.AgentAdapterPermission{
		AdapterID: "teamup.codex", AdapterVersion: "1", SubjectNamespace: "codex/thread-v1",
	}

	if got := InspectAgentAdapterAuthorization(runtimeTestProjectID, permission); got != AdapterNotAuthorized {
		t.Fatalf("missing config state = %q", got)
	}
	if _, err := os.Lstat(configRoot); !os.IsNotExist(err) {
		t.Fatalf("inspection created config root: %v", err)
	}

	path, err := localruntime.ProjectConfigPath(runtimeTestProjectID)
	if err != nil {
		t.Fatal(err)
	}
	config := projectConfig{FormatVersion: configFormatVersion, OnDemand: true, AgentAdapters: []httpapi.AgentAdapterPermission{permission}}
	if err := writeConfig(path, config); err != nil {
		t.Fatal(err)
	}
	if got := InspectAgentAdapterAuthorization(runtimeTestProjectID, permission); got != AdapterAuthorized {
		t.Fatalf("configured state = %q", got)
	}
	other := permission
	other.AdapterVersion = "2"
	if got := InspectAgentAdapterAuthorization(runtimeTestProjectID, other); got != AdapterNotAuthorized {
		t.Fatalf("mismatched tuple state = %q", got)
	}

	if err := os.WriteFile(path, []byte(`{"format_version":1,"on_demand":true,"secret":"must-not-escape"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := InspectAgentAdapterAuthorization(runtimeTestProjectID, permission); got != AdapterAuthUnknown {
		t.Fatalf("malformed state = %q", got)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := InspectAgentAdapterAuthorization(runtimeTestProjectID, permission); got != AdapterAuthUnknown {
		t.Fatalf("unsafe state = %q", got)
	}
}

func TestMaximumAdapterAllowlistFitsProjectConfigBound(t *testing.T) {
	entries := make([]httpapi.AgentAdapterPermission, 0, maxAgentAdapterEntries)
	for index := 0; index < maxAgentAdapterEntries; index++ {
		entries = append(entries, httpapi.AgentAdapterPermission{
			AdapterID:        strings.Repeat("a", 126) + fmt.Sprintf("%02d", index),
			AdapterVersion:   strings.Repeat("b", 128),
			SubjectNamespace: strings.Repeat("c", 128),
		})
	}
	path := filepath.Join(t.TempDir(), "config", "teamup", "projects", "prj_test", "config.json")
	config := projectConfig{FormatVersion: configFormatVersion, OnDemand: true, AgentAdapters: entries}
	if err := writeConfig(path, config); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > maxProjectConfigBytes {
		t.Fatalf("maximum allowlist encoded to %d bytes, cap %d", info.Size(), maxProjectConfigBytes)
	}
	if got, err := readConfig(path); err != nil || !reflect.DeepEqual(got, config) {
		t.Fatalf("maximum allowlist roundtrip = %#v, %v", got, err)
	}
}

func TestRuntimeDomainLoadsConfiguredAgentBootstrapAllowlist(t *testing.T) {
	root := t.TempDir()
	runtimeRoot, err := os.MkdirTemp("/tmp", "tu-r5-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtimeRoot) })
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("XDG_RUNTIME_DIR", runtimeRoot)
	paths, err := localruntime.ResolvePaths(runtimeTestProjectID)
	if err != nil {
		t.Fatal(err)
	}
	config := projectConfig{
		FormatVersion: configFormatVersion, OnDemand: true,
		AgentAdapters: []httpapi.AgentAdapterPermission{{
			AdapterID: "teamup.codex", AdapterVersion: "1", SubjectNamespace: "codex/thread-v1",
		}},
	}
	if err := writeConfig(filepath.Join(paths.ConfigDir, "config.json"), config); err != nil {
		t.Fatal(err)
	}
	server := &childServer{
		projectID: runtimeTestProjectID, nonce: "runtime-config-test",
		socketPath: paths.SocketPath, lockPath: paths.LifecycleLock, descriptorPath: paths.DescriptorPath,
	}
	if err := server.initializeDomain(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = server.repository.ShutdownSessions(context.Background())
		_ = server.store.Close()
	})
	request := httpapi.AgentBootstrapRequest{
		AdapterID: "teamup.codex", AdapterVersion: "1",
		SubjectNamespace: "codex/thread-v1", SubjectValue: "thread-one",
	}
	if err := server.agentBootstrap.AuthorizeAgentBootstrap(context.Background(), request); err != nil {
		t.Fatalf("configured adapter authorization = %v", err)
	}
	request.AdapterVersion = "2"
	if err := server.agentBootstrap.AuthorizeAgentBootstrap(context.Background(), request); !errors.Is(err, chat.ErrForbidden) {
		t.Fatalf("version mismatch authorization = %v", err)
	}
}

func TestSelectedLifecycleDefaults(t *testing.T) {
	if DefaultIdleGrace != 30*time.Second {
		t.Fatalf("idle grace = %s", DefaultIdleGrace)
	}
}

func TestPrivateConfigTreeRejectsExistingUnsafeDirectory(t *testing.T) {
	root := t.TempDir()
	teamup := filepath.Join(root, "teamup")
	if err := os.Mkdir(teamup, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(teamup, 0o755); err != nil {
		t.Fatal(err)
	}
	projectDirectory := filepath.Join(teamup, "projects", "prj_test")
	if err := ensurePrivateTree(projectDirectory); err == nil {
		t.Fatal("unsafe existing Teamup directory was silently chmodded")
	}
	info, err := os.Stat(teamup)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("unsafe existing directory was modified to %04o", info.Mode().Perm())
	}
}
