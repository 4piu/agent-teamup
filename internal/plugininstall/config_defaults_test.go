package plugininstall

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/toolchain"
	"github.com/4piu/agent-teamup/testenv"
)

func pluginConfigFile(root string) string {
	return filepath.Join(root, ".teamup", "config", "plugin.fixture.service.json")
}

func writeDefaultsFile(t *testing.T, bundle, contents string) {
	t.Helper()
	directory := filepath.Join(bundle, "config-defaults")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "settings.json"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A bundle's default settings become the plugin's file in the room's
// configuration folder, once; later installs never overwrite the user's file.
func TestPluginDefaultsBecomeThePluginFileOnceAndNeverOverwrite(t *testing.T) {
	root := testProject(t)
	first := testBundle(t, "1.0.0")
	writeDefaultsFile(t, first, `{"greeting":"first"}`)
	if _, err := InstallLocal(context.Background(), root, first); err != nil {
		t.Fatal(err)
	}
	target := pluginConfigFile(root)
	if data, err := os.ReadFile(target); err != nil || string(data) != `{"greeting":"first"}` {
		t.Fatalf("plugin file = %q, %v", data, err)
	}
	testenv.AssertPrivateFixture(t, target, 0o600)
	testenv.AssertPrivateFixture(t, filepath.Dir(target), os.ModeDir|0o700)
	testenv.AssertPrivateFixture(t, filepath.Dir(filepath.Dir(target)), os.ModeDir|0o700)
	if _, err := os.Lstat(filepath.Join(root, ".teamup", "plugin-config", "fixture.service", "defaults")); err == nil {
		t.Fatal("an immutable defaults candidate was still written")
	}
	if err := os.WriteFile(target, []byte(`{"greeting":"user edit"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	second := testBundle(t, "2.0.0")
	writeDefaultsFile(t, second, `{"greeting":"second"}`)
	for _, bundle := range []string{second, first} {
		if _, err := InstallLocal(context.Background(), root, bundle); err != nil {
			t.Fatal(err)
		}
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != `{"greeting":"user edit"}` {
		t.Fatalf("a later install changed the user's file: %q, %v", data, err)
	}
	if _, err := InspectOwnedConfig(root); err != nil {
		t.Fatalf("config inventory: %v", err)
	}
}

// A file an interrupted install left half-written is replaced on the next
// install, because only the installer's own temporary name is ever reused.
func TestPluginDefaultsRecoverFromAnInterruptedWrite(t *testing.T) {
	root := testProject(t)
	folder := filepath.Dir(pluginConfigFile(root))
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	bundle := testBundle(t, "1.0.0")
	writeDefaultsFile(t, bundle, `{"greeting":"complete"}`)
	if err := os.WriteFile(filepath.Join(folder, ".fixture.service.json.installing"), []byte(`{"greeting":"half`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, bundle); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(pluginConfigFile(root)); err != nil || string(data) != `{"greeting":"complete"}` {
		t.Fatalf("plugin file = %q, %v", data, err)
	}
	if entries, _ := os.ReadDir(folder); len(entries) != 1 {
		t.Fatalf("the temporary file remained: %v", entries)
	}
}

// Defaults the room could not load are refused before any selection or file.
func TestPluginDefaultsAreRefusedBeforeSelection(t *testing.T) {
	for name, test := range map[string]struct {
		prepare func(t *testing.T, bundle string)
		want    string
	}{
		"not an object": {func(t *testing.T, b string) { writeDefaultsFile(t, b, `[1]`) }, "JSON object"},
		"not JSON":      {func(t *testing.T, b string) { writeDefaultsFile(t, b, `{`) }, "not valid JSON"},
		"duplicate key": {func(t *testing.T, b string) { writeDefaultsFile(t, b, `{"a":1,"a":2}`) }, "twice"},
		"over the cap":  {func(t *testing.T, b string) { writeDefaultsFile(t, b, `{"a":"`+strings.Repeat("x", 256<<10)+`"}`) }, "at most"},
		"another file": {func(t *testing.T, b string) {
			writeDefaultsFile(t, b, `{}`)
			_ = os.WriteFile(filepath.Join(b, "config-defaults", "other.json"), []byte(`{}`), 0o600)
		}, "only settings.json"},
		"nested directory": {func(t *testing.T, b string) {
			writeDefaultsFile(t, b, `{}`)
			_ = os.Mkdir(filepath.Join(b, "config-defaults", "nested"), 0o700)
		}, "only settings.json"},
		"executable": {func(t *testing.T, b string) {
			writeDefaultsFile(t, b, `{}`)
			_ = os.Chmod(filepath.Join(b, "config-defaults", "settings.json"), 0o700)
		}, "nonexecutable"},
	} {
		if name == "executable" && runtime.GOOS == "windows" {
			continue // Windows identifies executables by extension.
		}
		root := testProject(t)
		bundle := testBundle(t, "1.0.0")
		test.prepare(t, bundle)
		_, err := InstallLocal(context.Background(), root, bundle)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: err = %v, want %q", name, err, test.want)
			continue
		}
		if doc, err := toolchain.Read(root); err != nil || len(doc.Plugins) != 0 {
			t.Errorf("%s: selection changed: %v %v", name, doc.Plugins, err)
		}
		if _, err := os.Lstat(filepath.Join(root, ".teamup", "config", "plugin.fixture.service.json")); err == nil {
			t.Errorf("%s: plugin configuration was created", name)
		}
		if _, err := InspectOwnedBundles(root); err != nil {
			t.Errorf("%s: left an unowned bundle: %v", name, err)
		}
	}
}

func TestBundleTemplateDefaultsAreCheckedAndStayInTheBundle(t *testing.T) {
	const schema = `{"type":"object","additionalProperties":{"type":"object","required":["adapter"],"properties":{"adapter":{"const":"codex-app-server"}}}}`
	for _, tc := range []struct {
		name, templates, want string
		declares, settings    bool
	}{
		{"alongside_settings", `{"codex":{"adapter":"codex-app-server"}}`, "", true, true},
		{"templates_only", `{"codex":{"adapter":"codex-app-server"}}`, "", true, false},
		{"invalid", `{"codex":{"adapter":"unsupported"}}`, `plugin config defaults: templates.json /codex/adapter: value must be 'codex-app-server'`, true, true},
		{"undeclared", `{}`, "plugin config defaults hold only settings.json and templates.json, regular files", false, true},
		{"empty_folder", "", "plugin config defaults hold only settings.json and templates.json, regular files", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, bundle := testProject(t), testBundle(t, "1.0.0")
			if tc.settings {
				writeDefaultsFile(t, bundle, `{}`)
			}
			if tc.templates != "" {
				writeBundleFile(t, bundle, "config-defaults/templates.json", tc.templates)
			} else if err := os.Mkdir(filepath.Join(bundle, "config-defaults"), 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.declares {
				declared := map[string]string{"templates.json": "template-schema.json"}
				if !tc.settings {
					declared["plugin.fixture.service.json"] = "settings-schema.json"
					writeBundleFile(t, bundle, "settings-schema.json", `{"type":"object","properties":{"example":{"type":"string","title":"Example","description":"An example setting.","default":"value"}}}`)
				}
				declareSchemas(t, bundle, declared)
				writeBundleFile(t, bundle, "template-schema.json", schema)
			}
			result, err := InstallLocal(t.Context(), root, bundle)
			folderFile := filepath.Join(root, ".teamup", "config", "templates.json")
			if _, err := os.Lstat(folderFile); !os.IsNotExist(err) {
				t.Fatalf("installation created a folder templates file: %v", err)
			}
			if tc.want != "" {
				if err == nil || err.Error() != tc.want {
					t.Fatalf("install error = %v, want %q", err, tc.want)
				}
				if doc, err := toolchain.Read(root); err != nil || len(doc.Plugins) != 0 {
					t.Fatalf("selection changed: %v, %v", doc.Plugins, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(pluginConfigFile(root)); (err == nil) != tc.settings {
				t.Fatalf("plugin settings copied = %v, want %v", err == nil, tc.settings)
			}
			path := filepath.Join(filepath.Dir(result.ManifestPath), "config-defaults", "templates.json")
			if data, err := os.ReadFile(path); err != nil || string(data) != tc.templates {
				t.Fatalf("installed defaults = %q, %v", data, err)
			}
			const existing = "invalid user configuration"
			if err := os.MkdirAll(filepath.Dir(folderFile), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(folderFile, []byte(existing), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := InstallLocal(t.Context(), root, bundle); err != nil {
				t.Fatalf("install with an existing folder file: %v", err)
			}
			if data, err := os.ReadFile(folderFile); err != nil || string(data) != existing {
				t.Fatalf("folder file changed: %q, %v", data, err)
			}
		})
	}
}
