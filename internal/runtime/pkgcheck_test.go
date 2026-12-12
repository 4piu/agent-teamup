//go:build linux

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestPKGCHECKRoomLoadRecordsOneEvent(t *testing.T) {
	root := t.TempDir()
	binding, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Create(root, toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform, Core: toolchain.Core{Source: "local", SourceRef: root, Version: "test", Commit: "test", BuildTime: "test", ExecutableSHA256: strings.Repeat("0", 64)}}); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, ".teamup", "config")
	room, err := openRoomConfig(folder)
	if err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(binding.Binding.ProjectID, filepath.Join(t.TempDir(), "state", "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	manager, err := session.NewManager("pkgcheck-config-test", session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := chat.New(context.Background(), store, manager, chat.Config{SettingsHolder: room.holder, Instructions: providerInstructions{provider: room.provider}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.BootstrapProject(context.Background(), "Owner", ""); err != nil {
		t.Fatal(err)
	}
	room.repository = repo
	room.retryBlocked = func(context.Context) map[string]error {
		t.Error("plugin load retried blocked hosts while provider notification was locked")
		return nil
	}
	bundle := t.TempDir()
	files := map[string]string{
		"manifest.json": fmt.Sprintf(`{"manifest_version":2,"plugin_id":"fixture.pkgcheck","component_kind":"service","display_name":"Fixture","plugin_version":"1.0.0","protocol":{"min":%d,"max":%d},"entrypoint":{"executable":"fixture","arguments":[]},"operations":[]}`, plugins.PluginProtocolVersion, plugins.PluginProtocolVersion),
		"fixture":       "#!/bin/sh\nexit 0\n", "THIRD_PARTY_NOTICES.txt": "fixture",
		"config-defaults/settings.json": `{"state_dir":"default"}`,
	}
	for name, data := range files {
		full := filepath.Join(bundle, name)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0600)
		if name == "fixture" {
			mode = 0700
		}
		if err := os.WriteFile(full, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := plugininstall.InstallLocal(context.Background(), root, bundle); err != nil {
		t.Fatal(err)
	}
	room.loadInstalledPlugin("fixture.pkgcheck")
	if err := room.loadPlugin("fixture.pkgcheck"); err != nil {
		t.Fatal(err)
	}
	document := room.Document(context.Background(), "")
	if document.FilesEdited == nil || *document.FilesEdited || string(document.Plugins["fixture.pkgcheck"]) != `{"state_dir":"default"}` {
		t.Fatalf("document: %+v", document)
	}
	var count int
	if err := store.DB().QueryRow("SELECT count(*) FROM durable_events WHERE event_type='config.changed'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("config.changed events = %d", count)
	}
	if got := room.pluginConfig("fixture.pkgcheck"); got.Revision != document.Revision || string(got.Sections["plugin"]) != `{"state_dir":"default"}` {
		t.Fatalf("start config: %+v", got)
	}
}

// This fixture uses initializeDomain, including the production BeforeStart wiring.
// The child records only its config, never its session credential.
//
// after, when given, runs once the initial bundle is installed and before the
// room starts: it is where a test writes a bad state by hand, since a package
// itself can no longer carry one.
func pkgcheckRunningRoom(t *testing.T, initialBundle string, after ...func(root string)) (*childServer, session.Session) {
	t.Helper()
	root := t.TempDir()
	selected, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Create(root, toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform, Core: toolchain.Core{Source: "local", SourceRef: root, Version: "test", Commit: "test", BuildTime: "test", ExecutableSHA256: strings.Repeat("0", 64)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := plugininstall.InstallLocal(context.Background(), root, initialBundle); err != nil {
		t.Fatal(err)
	}
	for _, f := range after {
		f(root)
	}
	paths, err := localruntime.ResolvePaths(root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	server := &childServer{projectRoot: root, projectID: selected.Binding.ProjectID, nonce: "pkgcheck-room-test", socketPath: paths.SocketPath, lockPath: paths.LifecycleLock, descriptorPath: paths.DescriptorPath}
	if err := server.initializeDomain(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.shutdownDomain(ctx); err != nil {
			t.Error(err)
		}
		server.store.Close()
	})
	api, err := httpapi.New(httpapi.Config{Repository: server.repository, ServiceAuthentication: server.plugins})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	api.Register(mux)
	listener, err := net.Listen("unix", paths.SocketPath)
	if err != nil {
		t.Fatal(err)
	}
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	done := make(chan error, 1)
	go func() { done <- httpServer.Serve(listener) }()
	t.Cleanup(func() {
		httpServer.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	operator, err := server.repository.IssueOperatorSession(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	return server, operator.Session
}

func pkgcheckRuntimeBundle(t *testing.T, version, defaults, schema, capture string) string {
	t.Helper()
	bundle := t.TempDir()
	manifest := map[string]any{"manifest_version": 2, "plugin_id": "fixture.pkgcheck", "component_kind": "service", "display_name": "Fixture", "plugin_version": version, "protocol": map[string]int{"min": plugins.PluginProtocolVersion, "max": plugins.PluginProtocolVersion}, "entrypoint": map[string]any{"executable": "fixture", "arguments": []string{capture}}, "operations": []any{}}
	if schema != "" {
		manifest["config_schemas"] = map[string]string{"plugin.fixture.pkgcheck.json": "schema.json"}
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"manifest.json": string(encoded), "THIRD_PARTY_NOTICES.txt": "fixture", "fixture": `#!/usr/bin/python3
import http.client, json, os, signal, socket, sys
with os.fdopen(int(os.environ["TEAMUP_BOOTSTRAP_FD"])) as f:
    bootstrap = json.load(f)
connection = http.client.HTTPConnection("teamup", timeout=2)
connection.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
connection.sock.settimeout(2)
connection.sock.connect("\0" + bootstrap["socket_path"][1:])
connection.request("GET", "/v1/session/service-context", headers={"Authorization": "TeamupSession " + bootstrap["session_handle"]})
response = connection.getresponse()
if response.status != 200:
    sys.exit("service-context refused: " + str(response.status))
context = json.load(response)
connection.close()
with open(sys.argv[1] + ".new", "w") as f:
    json.dump(context.get("config", {}), f)
os.replace(sys.argv[1] + ".new", sys.argv[1])
signal.pause()
`}
	if defaults != "" {
		files["config-defaults/settings.json"] = defaults
	}
	if schema != "" {
		files["schema.json"] = schema
	}
	for name, data := range files {
		full := filepath.Join(bundle, name)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0600)
		if name == "fixture" {
			mode = 0700
		}
		if err := os.WriteFile(full, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	return bundle
}

func pkgcheckReadLaunch(t *testing.T, path string) plugins.PluginConfig {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			var config plugins.PluginConfig
			if err := json.Unmarshal(data, &config); err != nil {
				t.Fatal(err)
			}
			return config
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("child did not record its launch config")
	return plugins.PluginConfig{}
}

func pkgcheckConfigEvents(t *testing.T, server *childServer) int {
	t.Helper()
	var count int
	if err := server.store.DB().QueryRow("SELECT count(*) FROM durable_events WHERE event_type='config.changed' AND target_service_id IS NULL").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestRoomStartsWithReadableProjectState(t *testing.T) {
	capture := filepath.Join(t.TempDir(), "launch")
	bundle := pkgcheckRuntimeBundle(t, "1.0.0", "", "", capture)
	modes := map[string]os.FileMode{"": 0o755, "config/settings.json": 0o644, "data/room.sqlite3": 0o644}
	server, actor := pkgcheckRunningRoom(t, bundle, func(root string) {
		state := filepath.Join(root, ".teamup")
		config := filepath.Join(state, "config")
		if err := os.MkdirAll(config, 0o700); err != nil {
			t.Fatal(err)
		}
		writeConfigFile(t, state, "settings.json", `{"format_version":2}`)
		binding, err := project.ReadBinding(filepath.Join(state, "project.json"))
		if err != nil {
			t.Fatal(err)
		}
		store, err := storage.Open(binding.ProjectID, filepath.Join(state, "data", "room.sqlite3"))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		for name, mode := range modes {
			if err := os.Chmod(filepath.Join(state, name), mode); err != nil {
				t.Fatal(err)
			}
		}
	})
	if result, err := server.pluginHost.Enable(context.Background(), actor, "fixture.pkgcheck", plugins.EnableRequest{}); err != nil || result.StartFailure != "" {
		t.Fatalf("enable plugin: %+v, %v", result, err)
	}
	pkgcheckReadLaunch(t, capture)
	for name, mode := range modes {
		path := filepath.Join(server.projectRoot, ".teamup", name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != mode {
			t.Errorf("%s permissions after start = %o, want %o", path, got, mode)
		}
	}
}

func TestPKGCHECKLauncherRestartLoadsThroughRoomWiring(t *testing.T) {
	capture := filepath.Join(t.TempDir(), "config.json")
	first := pkgcheckRuntimeBundle(t, "1.0.0", "", "", capture)
	server, actor := pkgcheckRunningRoom(t, first)
	if result, err := server.pluginHost.Enable(context.Background(), actor, "fixture.pkgcheck", plugins.EnableRequest{}); err != nil || result.StartFailure != "" {
		t.Fatalf("initial enable: %+v %v", result, err)
	}
	if config := pkgcheckReadLaunch(t, capture); len(config.Sections["plugin"]) != 0 {
		t.Fatalf("v1 unexpectedly has settings: %+v", config)
	}
	if err := os.Remove(capture); err != nil {
		t.Fatal(err)
	}
	before := pkgcheckConfigEvents(t, server)
	second := pkgcheckRuntimeBundle(t, "2.0.0", `{"state_dir":"launcher defaults"}`, "", capture)
	if _, err := plugininstall.InstallLocal(context.Background(), server.projectRoot, second); err != nil {
		t.Fatal(err)
	}
	if _, err := server.pluginHost.Restart(context.Background(), actor, "fixture.pkgcheck"); err != nil {
		t.Fatal(err)
	}
	config := pkgcheckReadLaunch(t, capture)
	if pkgcheckStateDir(t, config) != "launcher defaults" {
		t.Fatalf("restart lost launcher settings: %+v", config)
	}
	if config.Revision != server.config.provider.Current().Revision || server.config.provider.FilesEdited() {
		t.Fatal("restart did not apply the folder revision")
	}
	if got := pkgcheckConfigEvents(t, server) - before; got != 1 {
		t.Fatalf("restart config.changed count=%d", got)
	}
}

func TestPKGCHECKRepairedBundleClearsProblemsAndStarts(t *testing.T) {
	for _, defect := range []string{"own file", "host schema"} {
		t.Run(defect, func(t *testing.T) {
			capture := filepath.Join(t.TempDir(), "config.json")
			schema := `{"type":"object","required":["state_dir"],"properties":{"state_dir":{"type":"string","title":"State directory","description":"Directory for worker state. Applies at the next start.","default":"default"}}}`
			// A package can't carry either defect, so v1 installs valid and the
			// defect is written by hand before the room starts.
			first := pkgcheckRuntimeBundle(t, "1.0.0", `{"state_dir":"repaired"}`, strings.Replace(schema, `"default":"default"`, `"default":"repaired"`, 1), capture)
			server, actor := pkgcheckRunningRoom(t, first, func(root string) {
				if defect == "own file" {
					if err := os.WriteFile(filepath.Join(root, ".teamup", "config", "plugin.fixture.pkgcheck.json"), []byte(`{"state_dir":42}`), 0600); err != nil {
						t.Fatal(err)
					}
					return
				}
				if err := os.WriteFile(pkgcheckInstalledFile(t, root, "schema.json"), []byte(`{"type":"not-a-schema-type"}`), 0600); err != nil {
					t.Fatal(err)
				}
			})
			if len(server.config.provider.Current().Problems) == 0 {
				t.Fatal("v1 defect was not reported")
			}
			if defect == "host schema" {
				if _, blocked := server.config.provider.HostSchemaProblem("fixture.pkgcheck"); !blocked {
					t.Fatal("v1 host was not blocked")
				}
			}
			// Fix the owner's file as well as selecting a repaired bundle. Installation
			// must preserve that file and the room must discard v1's failure state.
			own := filepath.Join(server.projectRoot, ".teamup", "config", "plugin.fixture.pkgcheck.json")
			if err := os.WriteFile(own, []byte(`{"state_dir":"repaired"}`), 0600); err != nil {
				t.Fatal(err)
			}
			second := pkgcheckRuntimeBundle(t, "2.0.0", `{"state_dir":"default"}`, schema, capture)
			if _, err := plugininstall.InstallLocal(context.Background(), server.projectRoot, second); err != nil {
				t.Fatal(err)
			}
			before := pkgcheckConfigEvents(t, server)
			if result, err := server.pluginHost.Enable(context.Background(), actor, "fixture.pkgcheck", plugins.EnableRequest{}); err != nil || result.StartFailure != "" {
				t.Fatalf("repaired enable: %+v %v", result, err)
			}
			if config := pkgcheckReadLaunch(t, capture); pkgcheckStateDir(t, config) != "repaired" {
				t.Fatalf("repaired config: %+v", config)
			}
			if problems := server.config.provider.Current().Problems; len(problems) != 0 {
				t.Fatalf("stale problem lines: %v", problems)
			}
			if problem, blocked := server.config.provider.HostSchemaProblem("fixture.pkgcheck"); blocked {
				t.Fatalf("stale host block: %s", problem)
			}
			if got := pkgcheckConfigEvents(t, server) - before; got != 1 {
				t.Fatalf("repair config.changed count=%d", got)
			}
		})
	}
}

func TestPKGCHECKInstalledProblemLoggedOnce(t *testing.T) {
	root := t.TempDir()
	selected, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Create(root, toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform, Core: toolchain.Core{Source: "local", SourceRef: root, Version: "test", Commit: "test", BuildTime: "test", ExecutableSHA256: strings.Repeat("0", 64)}}); err != nil {
		t.Fatal(err)
	}
	_ = selected
	room, err := openRoomConfig(filepath.Join(root, ".teamup", "config"))
	if err != nil {
		t.Fatal(err)
	}
	bundle := pkgcheckRuntimeBundle(t, "1.0.0", `{"state_dir":"default"}`, `{"type":"object","properties":{"state_dir":{"type":"string","title":"State directory","description":"Directory for worker state. Applies at the next start.","default":"default"}}}`, filepath.Join(t.TempDir(), "config.json"))
	if _, err := plugininstall.InstallLocal(context.Background(), root, bundle); err != nil {
		t.Fatal(err)
	}
	// A package can't ship defaults its own schema refuses: write the bad file by hand.
	if err := os.WriteFile(filepath.Join(root, ".teamup", "config", "plugin.fixture.pkgcheck.json"), []byte(`{"state_dir":42}`), 0600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	prior := serverLogOutput
	serverLogOutput = &logs
	defer func() { serverLogOutput = prior }()
	room.loadInstalledPlugin("fixture.pkgcheck")
	problems := room.provider.Current().Problems
	if len(problems) != 1 {
		t.Fatal(problems)
	}
	if count := strings.Count(logs.String(), problems[0].String()); count != 1 {
		t.Fatalf("problem logged %d times: %s", count, &logs)
	}
}

// pkgcheckInstalledFile returns the installed copy of a bundle member of the
// fixture plugin, made writable so a test can break it by hand.
func pkgcheckInstalledFile(t *testing.T, root, name string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(root, ".teamup", "programs", "plugins", "fixture.pkgcheck", "*", "*", name))
	if err != nil || len(matches) != 1 {
		t.Fatalf("installed %s: %v %v", name, matches, err)
	}
	if err := os.Chmod(filepath.Dir(matches[0]), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(matches[0], 0600); err != nil {
		t.Fatal(err)
	}
	return matches[0]
}

func pkgcheckStateDir(t *testing.T, config plugins.PluginConfig) string {
	t.Helper()
	var section struct {
		StateDir string `json:"state_dir"`
	}
	if err := json.Unmarshal(config.Sections["plugin"], &section); err != nil {
		t.Fatal(err)
	}
	return section.StateDir
}
