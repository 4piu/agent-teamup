package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func addTestPluginSettings(t *testing.T, root, id, file, schema string) {
	t.Helper()
	const version = "1.0.0"
	digest := strings.Repeat("0", 64)
	manifest := filepath.ToSlash(filepath.Join(".teamup", "programs", "plugins", id, version, digest, "manifest.json"))
	dir := filepath.Dir(filepath.Join(root, manifest))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	executable := toolchain.ProgramName("fixture")
	if err := os.WriteFile(filepath.Join(dir, executable), []byte("fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	declaration := ""
	if file != "" {
		declaration = fmt.Sprintf(`,"config_schemas":{%q:"settings.schema.json"}`, file)
	}
	data := fmt.Sprintf(`{"manifest_version":2,"plugin_id":%q,"component_kind":"client","display_name":"Fixture","plugin_version":%q,"protocol":{"min":2,"max":2},"entrypoint":{"executable":%q,"arguments":[]},"operations":[]%s}`, id, version, executable, declaration)
	if err := os.WriteFile(filepath.Join(root, manifest), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if declaration != "" {
		if err := os.WriteFile(filepath.Join(dir, "settings.schema.json"), []byte(schema), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := toolchain.Update(root, func(doc *toolchain.Document) error {
		doc.Plugins[id] = toolchain.Plugin{
			Source: "local", SourceRef: dir, Version: version, Revision: 1, Manifest: manifest,
			ManifestSHA256: digest, ExecutableSHA256: digest, BundleSHA256: digest,
		}
		doc.PluginRevisions[id] = 1
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStoppedConfigSetsTheLongestPluginPrefixAndDisplaysSchemaOrder(t *testing.T) {
	file, run := stoppedProject(t)
	root := filepath.Dir(filepath.Dir(filepath.Dir(file)))
	const schema = `{"type":"object","additionalProperties":false,"properties":{"size":{"type":"integer","title":"Size","description":"The number of items to show.","default":3,"minimum":1,"maximum":5,"x-teamup-unit":"count"},"label":{"type":"string","title":"Label","description":"The label shown above the items.","default":"List","x-teamup-unit":"widgets"}}}`
	digest := strings.Repeat("0", 64)
	if err := toolchain.Create(root, toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core: toolchain.Core{Source: "local", SourceRef: root, Version: "fixture", Commit: "fixture", BuildTime: "fixture", ExecutableSHA256: digest}}); err != nil {
		t.Fatal(err)
	}
	addTestPluginSettings(t, root, "teamup.notes", "plugin.notes.json", schema)
	addTestPluginSettings(t, root, "notes.detail", "plugin.notes.detail.json", schema)
	if code, _, diagnostic := run("set", "notes.detail.size", "5"); code != ExitOK || diagnostic != "" {
		t.Fatalf("set: %d %s", code, diagnostic)
	}
	pluginFile := filepath.Join(filepath.Dir(file), "plugin.notes.detail.json")
	data, err := os.ReadFile(pluginFile)
	var saved map[string]int
	if err != nil || json.Unmarshal(data, &saved) != nil || saved["size"] != 5 {
		t.Fatalf("saved %s, %v", data, err)
	}
	if code, _, diagnostic := run("set", "notes.detail.size", "6"); code != ExitFailure || !strings.Contains(diagnostic, "plugin.notes.detail.json: /size:") {
		t.Fatalf("invalid set: %d %s", code, diagnostic)
	}
	if code, _, diagnostic := run("set", "absent.size", "5"); code != ExitFailure || diagnostic != "teamup: config set: no setting named absent.size.\n" {
		t.Fatalf("unknown set: %d %s", code, diagnostic)
	}
	if code, out, diagnostic := run("show"); code != ExitOK || !strings.Contains(out, "notes.size: 3. Default 3. The number of items to show.\nnotes.label: \"List\"") ||
		!strings.Contains(out, "notes.detail.size: 5. Default 3. The number of items to show.\nnotes.detail.label: \"List\"") ||
		strings.Index(out, "notes.size:") >= strings.Index(out, "notes.detail.size:") {
		t.Fatalf("show: %d %s %s", code, diagnostic, out)
	}
	code, out, diagnostic := run("show", "--json")
	var document struct {
		Configuration struct {
			Plugins map[string]configprovider.PluginSettingsSection `json:"plugins"`
		} `json:"configuration"`
	}
	if code != ExitOK || json.Unmarshal([]byte(out), &document) != nil || len(document.Configuration.Plugins) != 2 {
		t.Fatalf("show --json: %d %s %s", code, diagnostic, out)
	}
	plugin := document.Configuration.Plugins["notes.detail"]
	if plugin.Short != "notes.detail" || plugin.File != "plugin.notes.detail.json" || len(plugin.Entries) != 2 {
		t.Fatalf("plugin settings: %+v", plugin)
	}
	size := plugin.Entries[0]
	if size.Key != "size" || size.Kind != "integer" || string(size.Value) != "5" || string(size.Default) != "3" || size.Title != "Size" ||
		size.Unit != "count" || string(size.Minimum) != "1" || string(size.Maximum) != "5" {
		t.Fatalf("size entry: %+v", size)
	}
	if label := plugin.Entries[1]; label.Key != "label" || label.Unit != "" {
		t.Fatalf("label entry: %+v", label)
	}
	t.Run("running room uses the full ID and reports each problem", func(t *testing.T) {
		var routes []string
		client := &chatAPIClient{http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
			routes = append(routes, request.Method+" "+request.URL.Path)
			if request.Method == http.MethodGet {
				return chatTestResponse(`{"revision":"current"}`), nil
			}
			var body struct {
				Revision string         `json:"expected_revision"`
				Values   map[string]int `json:"values"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil || body.Revision != "current" || len(body.Values) != 1 || body.Values["size"] != 6 {
				t.Errorf("write payload = %+v, error = %v", body, err)
			}
			response := chatTestResponse(`{"error":{"code":"config_invalid","message":"Nothing written."},"problems":["The first problem.","The second problem."]}`)
			response.StatusCode = http.StatusBadRequest
			return response, nil
		})}}
		var diagnostic bytes.Buffer
		if code := configSetRunning(t.Context(), client, "handle", "", "notes.size", json.RawMessage("6"), &bytes.Buffer{}, &diagnostic); code != ExitFailure ||
			diagnostic.String() != "The first problem.\nThe second problem.\n" ||
			strings.Join(routes, ", ") != "GET /v1/config, PUT /v1/config/plugins/teamup.notes" {
			t.Fatalf("running set = %d, routes = %v, diagnostic = %q", code, routes, diagnostic.String())
		}
	})

}

func TestConfigurationJSONKeepsSettingsWithoutASchema(t *testing.T) {
	file, run := stoppedProject(t)
	root := filepath.Dir(filepath.Dir(filepath.Dir(file)))
	digest := strings.Repeat("0", 64)
	const id = "acme.notes"
	if err := toolchain.Create(root, toolchain.Document{
		FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core: toolchain.Core{Source: "local", SourceRef: root, Version: "fixture", Commit: "fixture", BuildTime: "fixture", ExecutableSHA256: digest},
	}); err != nil {
		t.Fatal(err)
	}
	addTestPluginSettings(t, root, id, "", "")
	if err := os.WriteFile(filepath.Join(filepath.Dir(file), "plugin.acme.notes.json"), []byte(`{"label":"Notes","enabled":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, diagnostic := run("show", "--json")
	expected := `"plugins":{"acme.notes":{"short":"acme.notes","file":"plugin.acme.notes.json","entries":[{"key":"enabled","kind":"other","value":true},{"key":"label","kind":"other","value":"Notes"}]}}`
	if code != ExitOK || diagnostic != "" || !strings.Contains(out, expected) {
		t.Fatalf("show --json: %d %s %s", code, diagnostic, out)
	}
	if code, out, diagnostic := run("show"); code != ExitOK || diagnostic != "" || strings.Contains(out, "acme.notes.") {
		t.Fatalf("show: %d %s %s", code, diagnostic, out)
	}
}

func TestSavedRoomAddressUsesThePluginSettings(t *testing.T) {
	file, _ := stoppedProject(t)
	root := filepath.Dir(filepath.Dir(filepath.Dir(file)))
	for _, test := range []struct{ settings, want string }{
		{`{"port":5123}`, "http://127.0.0.1:5123/"},
		{`{"port":5123.0}`, "http://127.0.0.1:5123/"},
		{`{"port":51230e-1}`, "http://127.0.0.1:5123/"},
		{`{"listen_host":"0.0.0.0","port":5123}`, "http://127.0.0.1:5123/"},
		{`{"listen_host":"::","port":5123}`, "http://127.0.0.1:5123/"},
		{`{"listen_host":"::1","port":5123}`, "http://[::1]:5123/"},
		{`{"port":5123,"public_url":"https://example.com/room/"}`, "https://example.com/room/"},
		{`{"port":0}`, ""},
		{`{"port":5123.00000000000001}`, ""},
		{`{"port":65536e0}`, ""},
		{`{"port":"5123"}`, ""},
	} {
		if err := os.WriteFile(filepath.Join(filepath.Dir(file), "plugin.webui.json"), []byte(test.settings), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := SavedRoomAddress(root); got != test.want {
			t.Errorf("address for %s = %q, want %q", test.settings, got, test.want)
		}
	}
}
