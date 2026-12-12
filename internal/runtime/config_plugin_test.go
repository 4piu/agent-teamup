//go:build linux

package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// A plugin is handed the room's current revision and only the sections it
// uses; a reload changes what it is handed, a plugin with no file gets none.
// Templates without an installed declaring host are not applied.
func TestRoomConfigHandsEachPluginItsOwnSections(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, configDir, "settings.json", `{"format_version":2}`)
	writeConfigFile(t, configDir, "templates.json", `{"fast":{"adapter":"codex-app-server","sandbox":"read-only"}}`)
	writeConfigFile(t, configDir, "plugin.session-manager.json", `{"codex_binary":"/opt/codex"}`)
	provider, problems := configprovider.Open(configFolder(configDir), configprovider.Options{
		PluginSelections: func() (map[string]string, error) {
			return map[string]string{plugins.SessionManagerPluginID: "fixture"}, nil
		},
	})
	if provider == nil {
		t.Fatal(problems)
	}
	room := &roomConfig{provider: provider}
	manager := room.pluginConfig(plugins.SessionManagerPluginID)
	if manager.Revision == "" || manager.Revision != room.provider.Current().Revision ||
		string(manager.Sections["plugin"]) != `{"codex_binary":"/opt/codex"}` || len(manager.Sections["templates"]) != 0 {
		t.Fatalf("session manager config = %+v", manager)
	}
	if other := room.pluginConfig("teamup.webui"); other.Revision == "" || len(other.Sections) != 0 {
		t.Fatalf("a plugin with no file was handed %+v", other)
	}
	writeConfigFile(t, configDir, "plugin.session-manager.json", `{"codex_binary":"/opt/codex2"}`)
	if result := room.Reload(context.Background()); !result.Applied || len(result.Problems) != 0 {
		t.Fatalf("reload = %+v", result)
	}
	after := room.pluginConfig(plugins.SessionManagerPluginID)
	if after.Revision == manager.Revision || string(after.Sections["plugin"]) != `{"codex_binary":"/opt/codex2"}` {
		t.Fatalf("after reload = %+v", after)
	}
}

func TestRoomConfigLoadsTemplatesFromTheSelectedBundle(t *testing.T) {
	root := t.TempDir()
	if _, err := Init(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Create(root, toolchain.Document{
		FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core: toolchain.Core{Source: "local", SourceRef: root, Version: "test", Commit: "test", BuildTime: "test", ExecutableSHA256: strings.Repeat("0", 64)},
	}); err != nil {
		t.Fatal(err)
	}
	configDir := filepath.Join(root, ".teamup")
	room, err := openRoomConfig(configFolder(configDir))
	if err != nil {
		t.Fatal(err)
	}
	if templates := room.Document(t.Context(), "").Templates; templates != nil {
		t.Fatalf("no declaring bundle: %s", templates)
	}

	bundle := t.TempDir()
	files := map[string]string{
		"manifest.json":                  fmt.Sprintf(`{"manifest_version":2,"plugin_id":"teamup.session-manager","component_kind":"service","display_name":"Agent manager","plugin_version":"1.0.0","protocol":{"min":%d,"max":%d},"entrypoint":{"executable":"fixture","arguments":[]},"operations":[],"config_schemas":{"templates.json":"templates.schema.json"}}`, plugins.PluginProtocolVersion, plugins.PluginProtocolVersion),
		"fixture":                        "#!/bin/sh\nexit 0\n",
		"THIRD_PARTY_NOTICES.txt":        "fixture",
		"templates.schema.json":          `{"type":"object","additionalProperties":{"type":"object","required":["adapter"]}}`,
		"config-defaults/templates.json": `{"codex":{"adapter":"codex-app-server"},"claude":{"adapter":"claude-stream-json"}}`,
	}
	for name, data := range files {
		path := filepath.Join(bundle, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o600)
		if name == "fixture" {
			mode = 0o700
		}
		if err := os.WriteFile(path, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := plugininstall.InstallLocal(t.Context(), root, bundle); err != nil {
		t.Fatal(err)
	}
	room.loadInstalledPlugin(plugins.SessionManagerPluginID)
	check := func(want ...string) {
		t.Helper()
		templates := room.Document(t.Context(), "").Templates
		if got := configprovider.TemplateIDs(templates); !slices.Equal(got, want) {
			t.Fatalf("applied templates = %s, want %v", templates, want)
		}
		if got := room.pluginConfig(plugins.SessionManagerPluginID).Sections["templates"]; string(got) != string(templates) {
			t.Fatalf("host templates = %s, room templates = %s", got, templates)
		}
	}
	check("codex", "claude")
	writeConfigFile(t, configDir, "templates.json", `{"private":{"adapter":"codex-app-server"}}`)
	if result := room.Reload(t.Context()); !result.Applied || !slices.Contains(result.Change.Sections, "templates") {
		t.Fatalf("overlay reload = %+v", result)
	}
	check("codex", "claude", "private")
}

// The room serves one revision everywhere: the bootstrap snapshot, `config
// show` and the plugin sections all carry the configuration's 12-hex digest.
func TestOneRevisionIsServedEverywhere(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, configDir, "settings.json", `{"format_version":2,"excerpt_bytes":300}`)
	room, err := openRoomConfig(configFolder(configDir))
	if err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		bootstrap, shown := room.snapshot().Revision, room.Document(context.Background(), "").Revision
		if len(bootstrap) != 12 || bootstrap != shown || bootstrap != room.pluginConfig("teamup.webui").Revision {
			t.Fatalf("bootstrap %q, config show %q, plugin %q", bootstrap, shown, room.pluginConfig("teamup.webui").Revision)
		}
	}
	check()
	writeConfigFile(t, configDir, "settings.json", `{"format_version":2,"excerpt_bytes":301}`)
	if result := room.Reload(context.Background()); !result.Applied {
		t.Fatalf("reload = %+v", result)
	}
	check()
}

// A reload that touches a plugin's sections also addresses that plugin's
// service; a change to settings alone addresses nobody.
func TestReloadAddressesTheAffectedServices(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, configDir, "settings.json", `{"format_version":2}`)
	room, err := openRoomConfig(configFolder(configDir))
	if err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(runtimeTestProjectID, filepath.Join(t.TempDir(), "state", "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	manager, err := session.NewManager("runtime-config-test", session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repository, err := chat.New(context.Background(), store, manager, chat.Config{SettingsHolder: room.holder, Instructions: providerInstructions{provider: room.provider}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.BootstrapProject(context.Background(), "Owner", ""); err != nil {
		t.Fatal(err)
	}
	room.repository = repository
	const service = "svc_00000000000000000000000000"
	var asked [][]string
	room.serviceTargets = func(_ context.Context, sections []string) []string {
		asked = append(asked, sections)
		if len(plugins.ConfigPlugins(sections)) == 0 {
			return nil
		}
		return []string{service}
	}
	count := func(query string) (n int) {
		if err := store.DB().QueryRow(query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	writeConfigFile(t, configDir, "settings.json", `{"format_version":2,"excerpt_bytes":300}`)
	if result := room.Reload(context.Background()); !result.Applied {
		t.Fatalf("reload = %+v", result)
	}
	if count("SELECT count(*) FROM durable_events WHERE event_type='config.changed'") != 1 {
		t.Fatal("a settings-only change addressed a service")
	}
	writeConfigFile(t, configDir, "templates.json", `{"fast":{"adapter":"codex-app-server"}}`)
	if result := room.Reload(context.Background()); !result.Applied {
		t.Fatalf("reload = %+v", result)
	}
	if count("SELECT count(*) FROM durable_events WHERE event_type='config.changed'") != 3 ||
		count("SELECT count(*) FROM durable_events WHERE event_type='config.changed' AND target_service_id='"+service+"'") != 1 {
		t.Fatal("the template change did not address the session manager's service once")
	}
}
