//go:build linux

package runtime

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins"
)

// A plugin is handed the room's current revision and only the sections it
// uses; a reload changes what it is handed, a plugin with no file gets none.
func TestRoomConfigHandsEachPluginItsOwnSections(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, configDir, "settings.json", `{"format_version":2}`)
	writeConfigFile(t, configDir, "templates.json", `{"fast":{"adapter":"codex-app-server","sandbox":"read-only"}}`)
	writeConfigFile(t, configDir, "plugins/teamup.session-manager.json", `{"codex_binary":"/opt/codex"}`)
	room, err := openRoomConfig(configFolder(configDir))
	if err != nil {
		t.Fatal(err)
	}
	manager := room.pluginConfig(plugins.SessionManagerPluginID)
	if manager.Revision == "" || manager.Revision != room.provider.Current().Revision ||
		string(manager.Sections["plugin"]) != `{"codex_binary":"/opt/codex"}` || len(manager.Sections["templates"]) == 0 {
		t.Fatalf("session manager config = %+v", manager)
	}
	if other := room.pluginConfig("teamup.webui"); other.Revision == "" || len(other.Sections) != 0 {
		t.Fatalf("a plugin with no file was handed %+v", other)
	}
	writeConfigFile(t, configDir, "plugins/teamup.session-manager.json", `{"codex_binary":"/opt/codex2"}`)
	if result := room.Reload(context.Background()); !result.Applied || len(result.Problems) != 0 {
		t.Fatalf("reload = %+v", result)
	}
	after := room.pluginConfig(plugins.SessionManagerPluginID)
	if after.Revision == manager.Revision || string(after.Sections["plugin"]) != `{"codex_binary":"/opt/codex2"}` {
		t.Fatalf("after reload = %+v", after)
	}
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
		bootstrap, shown := room.snapshot().Revision, room.Document(context.Background()).Revision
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
