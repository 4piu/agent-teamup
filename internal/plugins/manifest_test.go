//go:build !windows

package plugins

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPublishedResourceManifestHandshake(t *testing.T) {
	operation := Operation{ID: "worker.inspect", Version: 1, Destructive: false, AllowedCallers: []CallerRole{CallerOperator, CallerAgent},
		InputSchema:  json.RawMessage(`{"type":"object","required":["binding_id"],"properties":{"binding_id":{"type":"string"}}}`),
		ResultSchema: json.RawMessage(`{"type":"object","required":["service_generation","resource_id","resource_revision"],"properties":{"service_generation":{"type":"integer","minimum":1},"resource_id":{"type":"string"},"resource_revision":{"type":"integer","minimum":1}}}`)}
	resource := PublishedResource{Type: "binding", IDPattern: `^bnd_[a-z0-9]{3}$`, MaxActive: 256, ReadOperation: PublishedResourceReadOperation{OperationID: operation.ID, OperationVersion: 1, IDField: "binding_id"}}
	if err := validatePublishedResources(ComponentService, []PublishedResource{resource}, []Operation{operation}); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*PublishedResource, *Operation){
		"unanchored":     func(r *PublishedResource, _ *Operation) { r.IDPattern = `bnd_.*` },
		"quota":          func(r *PublishedResource, _ *Operation) { r.MaxActive = 0 },
		"destructive":    func(_ *PublishedResource, o *Operation) { o.Destructive = true },
		"missing caller": func(_ *PublishedResource, o *Operation) { o.AllowedCallers = []CallerRole{CallerOperator} },
		"missing input":  func(r *PublishedResource, _ *Operation) { r.ReadOperation.IDField = "missing" },
		"weak result":    func(_ *PublishedResource, o *Operation) { o.ResultSchema = json.RawMessage(`{"type":"object"}`) },
	} {
		t.Run(name, func(t *testing.T) {
			r, o := resource, operation
			mutate(&r, &o)
			if err := validatePublishedResources(ComponentService, []PublishedResource{r}, []Operation{o}); err == nil {
				t.Fatal("invalid published resource accepted")
			}
		})
	}
}

func writeExecutable(t *testing.T, path, marker string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	contents := "#!/bin/sh\nprintf executed > " + marker + "\n"
	if err := os.WriteFile(path, []byte(contents), 0o700); err != nil {
		t.Fatal(err)
	}
}

func writeManifest(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadManifestCanonicalizesPathsWithoutExecuting(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "executed")
	executable := filepath.Join(root, "bin", "fixture-plugin")
	writeExecutable(t, executable, marker)
	executableLink := filepath.Join(root, "bin", "plugin-link")
	if err := os.Symlink("fixture-plugin", executableLink); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(root, "plugin.json")
	writeManifest(t, manifestPath, marshalManifest(t, validManifestValue("bin/plugin-link")))
	manifestLink := filepath.Join(root, "manifest-link.json")
	if err := os.Symlink("plugin.json", manifestLink); err != nil {
		t.Fatal(err)
	}

	manifest, err := LoadManifest(manifestLink)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Path != manifestPath {
		t.Fatalf("manifest path=%q want=%q", manifest.Path, manifestPath)
	}
	if manifest.Entrypoint.Executable != executable {
		t.Fatalf("executable=%q want=%q", manifest.Entrypoint.Executable, executable)
	}
	if manifest.PluginID != "fixture.echo" || manifest.ComponentKind != ComponentService || len(manifest.Operations) != 1 {
		t.Fatalf("manifest=%#v", manifest)
	}
	if manifest.Entrypoint.Arguments[1] != "value with spaces" {
		t.Fatalf("arguments=%q", manifest.Entrypoint.Arguments)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("loading executed entrypoint; marker error=%v", err)
	}
	if string(manifest.Operations[0].InputSchema[:1]) != "{" || string(manifest.ResourceDisclosures[:1]) != "{" {
		t.Fatal("schemas and disclosures were not retained as JSON objects")
	}
}

func TestLoadManifestAcceptsAbsoluteExecutable(t *testing.T) {
	root := t.TempDir()
	pluginDirectory := filepath.Join(root, "manifest")
	if err := os.Mkdir(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(root, "elsewhere", "plugin")
	writeExecutable(t, executable, filepath.Join(root, "marker"))
	manifestPath := filepath.Join(pluginDirectory, "plugin.json")
	writeManifest(t, manifestPath, marshalManifest(t, validManifestValue(executable)))
	manifest, err := LoadManifest(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Entrypoint.Executable != executable {
		t.Fatalf("executable=%q", manifest.Entrypoint.Executable)
	}
}

func TestLoadManifestRejectsInvalidFilesAndEntrypoints(t *testing.T) {
	root := t.TempDir()
	executable := filepath.Join(root, "plugin")
	writeExecutable(t, executable, filepath.Join(root, "marker"))

	t.Run("oversized manifest", func(t *testing.T) {
		path := filepath.Join(root, "large.json")
		writeManifest(t, path, []byte(strings.Repeat(" ", MaxManifestBytes+1)))
		if _, err := LoadManifest(path); err == nil || !strings.Contains(err.Error(), "size") {
			t.Fatalf("error=%v", err)
		}
	})

	t.Run("non executable", func(t *testing.T) {
		path := filepath.Join(root, "not-executable")
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
		manifestPath := filepath.Join(root, "non-executable.json")
		writeManifest(t, manifestPath, marshalManifest(t, validManifestValue("not-executable")))
		if _, err := LoadManifest(manifestPath); err == nil || !strings.Contains(err.Error(), "not executable") {
			t.Fatalf("error=%v", err)
		}
	})

	t.Run("missing executable", func(t *testing.T) {
		path := filepath.Join(root, "missing-program.json")
		writeManifest(t, path, marshalManifest(t, validManifestValue("missing-program")))
		if _, err := LoadManifest(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("error=%v", err)
		}
	})

	t.Run("manifest is a directory", func(t *testing.T) {
		if _, err := LoadManifest(root); err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Fatalf("error=%v", err)
		}
	})

	t.Run("relative escape", func(t *testing.T) {
		directory := filepath.Join(root, "nested")
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		manifestPath := filepath.Join(directory, "escape.json")
		writeManifest(t, manifestPath, marshalManifest(t, validManifestValue("../plugin")))
		if _, err := LoadManifest(manifestPath); err == nil || !strings.Contains(err.Error(), "outside") {
			t.Fatalf("error=%v", err)
		}
	})

	t.Run("relative symlink escape", func(t *testing.T) {
		directory := filepath.Join(root, "linked")
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(executable, filepath.Join(directory, "plugin")); err != nil {
			t.Fatal(err)
		}
		manifestPath := filepath.Join(directory, "escape.json")
		writeManifest(t, manifestPath, marshalManifest(t, validManifestValue("plugin")))
		if _, err := LoadManifest(manifestPath); err == nil || !strings.Contains(err.Error(), "outside") {
			t.Fatalf("error=%v", err)
		}
	})
}

func TestManifestStrictJSON(t *testing.T) {
	valid := string(marshalManifest(t, validManifestValue("plugin")))
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"unknown top level", strings.Replace(valid, `"plugin_id":"fixture.echo"`, `"extra":true,"plugin_id":"fixture.echo"`, 1), "unknown field"},
		{"duplicate top level", strings.Replace(valid, `"plugin_id":"fixture.echo"`, `"plugin_id":"first","plugin_id":"fixture.echo"`, 1), "duplicate JSON field"},
		{"unknown protocol", strings.Replace(valid, `"max":2,"min":1`, `"max":2,"min":1,"extra":1`, 1), "unknown field"},
		{"duplicate nested schema", strings.Replace(valid, `"type":"string"`, `"type":"string","type":"number"`, 1), "duplicate JSON field"},
		{"trailing JSON", valid + `{}`, "trailing"},
		{"missing field", strings.Replace(valid, `"destructive":false,`, "", 1), "required field"},
		{"null arguments", strings.Replace(valid, `"arguments":["--fixed","value with spaces"]`, `"arguments":null`, 1), "arguments is required"},
		{"old permission field", strings.Replace(valid, `"plugin_id":"fixture.echo"`, `"requested_permissions":[],"plugin_id":"fixture.echo"`, 1), "unknown field"},
		{"old startup field", strings.Replace(valid, `"plugin_id":"fixture.echo"`, `"startup_modes":[],"plugin_id":"fixture.echo"`, 1), "unknown field"},
		{"null operations", strings.Replace(valid, `"operations":[`, `"operations_null":[`, 1), "required field"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := decodeManifest([]byte(test.raw)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error=%v, want substring %q", err, test.want)
			}
		})
	}
}

func TestManifestKindsAndProtocolRules(t *testing.T) {
	for _, kind := range []string{"connector", "client"} {
		value := validManifestValue("plugin")
		value["component_kind"] = kind
		value["operations"] = []any{}
		manifest, err := decodeManifest(marshalManifest(t, value))
		if err != nil || manifest.ComponentKind != ComponentKind(kind) {
			t.Fatalf("kind %s manifest=%#v err=%v", kind, manifest, err)
		}
	}

	tests := []struct {
		name   string
		mutate func(map[string]any)
		want   string
	}{
		{"unsupported kind", func(v map[string]any) { v["component_kind"] = "asset" }, "component_kind"},
		{"protocol too new", func(v map[string]any) { v["protocol"] = map[string]any{"min": 3, "max": 4} }, "protocol range"},
		{"client operations", func(v map[string]any) { v["component_kind"] = "client" }, "only services"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			value := validManifestValue("plugin")
			test.mutate(value)
			if _, err := decodeManifest(marshalManifest(t, value)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error=%v, want substring %q", err, test.want)
			}
		})
	}
}

func TestManifestEntrypointAndOperationBounds(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(map[string]any)
		want   string
	}{
		{"too many arguments", func(v map[string]any) {
			arguments := make([]any, MaxEntrypointArguments+1)
			v["entrypoint"].(map[string]any)["arguments"] = arguments
		}, "exceeds 32 items"},
		{"argument bytes", func(v map[string]any) {
			v["entrypoint"].(map[string]any)["arguments"] = []any{strings.Repeat("x", MaxEntrypointArgsBytes+1)}
		}, "total bytes"},
		{"too many operations", func(v map[string]any) {
			prototype := v["operations"].([]any)[0]
			values := make([]any, MaxOperations+1)
			for i := range values {
				values[i] = prototype
			}
			v["operations"] = values
		}, "exceeds 64 items"},
		{"description bytes", func(v map[string]any) {
			v["operations"].([]any)[0].(map[string]any)["description"] = strings.Repeat("x", MaxOperationDescriptionBytes+1)
		}, "description"},
		{"duplicate operation", func(v map[string]any) {
			prototype := v["operations"].([]any)[0]
			v["operations"] = []any{prototype, prototype}
		}, "duplicate operation"},
		{"empty callers", func(v map[string]any) {
			v["operations"].([]any)[0].(map[string]any)["allowed_callers"] = []any{}
		}, "allowed_callers"},
		{"duplicate caller", func(v map[string]any) {
			v["operations"].([]any)[0].(map[string]any)["allowed_callers"] = []any{"operator", "operator"}
		}, "duplicate caller"},
		{"unknown caller", func(v map[string]any) {
			v["operations"].([]any)[0].(map[string]any)["allowed_callers"] = []any{"service"}
		}, "unsupported caller"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			value := validManifestValue("plugin")
			test.mutate(value)
			if _, err := decodeManifest(marshalManifest(t, value)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error=%v, want substring %q", err, test.want)
			}
		})
	}
}

func TestManifestSchemaAndDisclosureValidation(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(map[string]any)
		want   string
	}{
		{"schema array", func(v map[string]any) {
			v["operations"].([]any)[0].(map[string]any)["input_schema"] = []any{}
		}, "JSON object"},
		{"wrong dialect", func(v map[string]any) {
			v["operations"].([]any)[0].(map[string]any)["input_schema"] = map[string]any{"$schema": "http://json-schema.org/draft-07/schema#"}
		}, "$schema"},
		{"external reference", func(v map[string]any) {
			v["operations"].([]any)[0].(map[string]any)["input_schema"] = map[string]any{"$ref": "https://example.test/schema"}
		}, "fragment-only"},
		{"invalid keyword", func(v map[string]any) {
			v["operations"].([]any)[0].(map[string]any)["input_schema"] = map[string]any{"type": 7}
		}, "compile Draft"},
		{"oversized schema", func(v map[string]any) {
			v["operations"].([]any)[0].(map[string]any)["input_schema"] = map[string]any{"$comment": strings.Repeat("x", MaxOperationSchemaBytes)}
		}, "no larger"},
		{"disclosure array", func(v map[string]any) { v["resource_disclosures"] = []any{} }, "resource_disclosures"},
		{"disclosure null", func(v map[string]any) { v["resource_disclosures"] = nil }, "resource_disclosures"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			value := validManifestValue("plugin")
			test.mutate(value)
			if _, err := decodeManifest(marshalManifest(t, value)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error=%v, want substring %q", err, test.want)
			}
		})
	}
}

// A program member linked to a file with another suffix is judged by the
// member's own name, the name the install publishes, and by the file's type
// and access.
func TestBundleExecutableLinkedToATargetWithAnotherSuffix(t *testing.T) {
	root := t.TempDir()
	member := filepath.Join(root, "bundle", "bin", programFileName("demo"))
	target := filepath.Join(root, "outside", "demo.bin")
	writeExecutable(t, target, filepath.Join(root, "marker"))
	if err := os.MkdirAll(filepath.Dir(member), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, member); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	got, err := resolveBundleExecutable(filepath.Join(root, "bundle"), "bin/"+programFileName("demo"))
	if err != nil {
		t.Fatal(err)
	}
	if got != member {
		t.Fatalf("executable=%q, want the member %q", got, member)
	}
}

func programFileName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}
