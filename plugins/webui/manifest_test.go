package webui

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/4piu/agent-teamup/internal/configprovider"
)

func TestManifestIsForegroundClient(t *testing.T) {
	data, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		ManifestVersion int               `json:"manifest_version"`
		PluginID        string            `json:"plugin_id"`
		ComponentKind   string            `json:"component_kind"`
		ManagedAdapters []any             `json:"managed_adapters"`
		Operations      []any             `json:"operations"`
		ConfigSchemas   map[string]string `json:"config_schemas"`
		Entrypoint      struct {
			Executable string   `json:"executable"`
			Arguments  []string `json:"arguments"`
		} `json:"entrypoint"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if document.ManifestVersion != 2 || document.PluginID != webUIPluginID || document.ComponentKind != "client" {
		t.Fatalf("manifest identity = %#v", document)
	}
	if len(document.ManagedAdapters) != 0 || len(document.Operations) != 0 {
		t.Fatalf("manifest authority = %#v", document)
	}
	if len(document.ConfigSchemas) != 1 || document.ConfigSchemas["plugin.webui.json"] != "schemas/plugin.schema.json" {
		t.Fatalf("configuration schemas = %v", document.ConfigSchemas)
	}
	if document.Entrypoint.Executable != "teamup-webui" || len(document.Entrypoint.Arguments) != 0 {
		t.Fatalf("manifest entrypoint = %#v", document.Entrypoint)
	}
}

func TestPackagedSettingsMatchTheWebUISchema(t *testing.T) {
	schema, err := os.ReadFile("schemas/plugin.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := os.ReadFile("config-defaults/settings.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := configprovider.CheckPluginFileAgainst(schema, defaults); err != nil {
		t.Fatal(err)
	}
	if err := configprovider.CheckPluginAnnotations(schema, defaults); err != nil {
		t.Fatal(err)
	}
	for _, document := range []string{
		`{"listen_host":"localhost","port":0,"public_url":""}`,
		`{"listen_host":"2001:db8::1","port":65535,"public_url":"https://example.com/teamup/"}`,
	} {
		if err := configprovider.CheckPluginFileAgainst(schema, []byte(document)); err != nil {
			t.Errorf("%s: %v", document, err)
		}
	}
	for _, document := range []string{
		`{"listen_host":"example.com"}`,
		`{"listen_host":"999.0.0.1"}`,
		`{"port":65536}`,
		`{"port":2.5}`,
		`{"public_url":"/teamup"}`,
		`{"public_url":"https://example.com/teamup/?a=b"}`,
		`{"public_url":"https://example.com/teamup/#fragment"}`,
		`{"colour":"red"}`,
	} {
		if err := configprovider.CheckPluginFileAgainst(schema, []byte(document)); err == nil {
			t.Errorf("accepted %s", document)
		}
	}
}

func TestPackagedPublicAddressMatchesTheLauncher(t *testing.T) {
	schema, err := os.ReadFile("schemas/plugin.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{
		"https://example.com/",
		"HTTP://localhost:8080/",
		"https://[::1]:8443/room/...",
		"https://[::1]:8443/room/.../",
		"https://example.com/one/.well-known/two.three/",
		"https://example.com",
		"https://example.com/teamup",
		"https://example.com/a//b/",
		"https://example.com/a/./b/",
		"https://example.com/a/../b/",
		"https://example.com/a/%2e/",
		"https://example.com/room/?",
		"https://example.com/room/#",
		"https://user@example.com/room/",
		"https://example.com:/room/",
		"https://:123/room/",
		"https://example.com/has space/",
	} {
		document, err := json.Marshal(map[string]string{"public_url": address})
		if err != nil {
			t.Fatal(err)
		}
		_, launcherErr := parsePublicURL(address)
		schemaErr := configprovider.CheckPluginFileAgainst(schema, document)
		if (launcherErr == nil) != (schemaErr == nil) {
			t.Errorf("%q: launcher error = %v, schema error = %v", address, launcherErr, schemaErr)
		}
	}
}
