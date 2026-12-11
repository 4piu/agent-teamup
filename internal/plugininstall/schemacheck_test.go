package plugininstall

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func declareSchemas(t *testing.T, bundle string, schemas map[string]string) {
	t.Helper()
	path := filepath.Join(bundle, "manifest.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	doc["config_schemas"] = schemas
	if data, err = json.Marshal(doc); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeBundleFile(t *testing.T, bundle, rel, contents string) {
	t.Helper()
	path := filepath.Join(bundle, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

const ownKey = "plugins/fixture.service.json"
const strictSchema = `{"type":"object","properties":{"n":{"type":"integer"}},"required":["n"]}`

// These cases validate schemas and defaults in real bundle folders.
func TestSCHEMACHECKContentCheck(t *testing.T) {
	big := `{"description":"` + strings.Repeat("x", configprovider.MaxJSONSectionBytes) + `"}`
	cases := []struct {
		name  string
		build func(t *testing.T, b string)
		want  string // empty: passes
	}{
		{"absent", func(t *testing.T, b string) { declareSchemas(t, b, map[string]string{ownKey: "schemas/own.json"}) }, "config_schemas " + ownKey + ": schemas/own.json"},
		{"directory", func(t *testing.T, b string) {
			declareSchemas(t, b, map[string]string{ownKey: "schemas"})
			if err := os.Mkdir(filepath.Join(b, "schemas"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, "config_schemas " + ownKey + ": schemas"},
		{"link to a schema file", func(t *testing.T, b string) {
			declareSchemas(t, b, map[string]string{ownKey: "own.json"})
			writeBundleFile(t, b, "real.json", `{}`)
			if err := os.Symlink("real.json", filepath.Join(b, "own.json")); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"link that leads nowhere", func(t *testing.T, b string) {
			declareSchemas(t, b, map[string]string{ownKey: "own.json"})
			if err := os.Symlink("missing.json", filepath.Join(b, "own.json")); err != nil {
				t.Fatal(err)
			}
		}, "config_schemas " + ownKey + ": own.json"},
		{"not json", func(t *testing.T, b string) {
			declareSchemas(t, b, map[string]string{ownKey: "own.json"})
			writeBundleFile(t, b, "own.json", `not json`)
		}, "config_schemas " + ownKey + ": own.json"},
		{"uncompilable", func(t *testing.T, b string) {
			declareSchemas(t, b, map[string]string{ownKey: "own.json"})
			writeBundleFile(t, b, "own.json", `{"$ref":"https://example.invalid/other.json"}`)
		}, "config_schemas " + ownKey + ": own.json"},
		{"oversize", func(t *testing.T, b string) {
			declareSchemas(t, b, map[string]string{ownKey: "own.json"})
			writeBundleFile(t, b, "own.json", big)
		}, "larger than the limit"},
		{"two valid", func(t *testing.T, b string) {
			declareSchemas(t, b, map[string]string{ownKey: "own.json", "templates.json": "t.json"})
			writeBundleFile(t, b, "own.json", strictSchema)
			writeBundleFile(t, b, "t.json", `{"type":"object"}`)
		}, ""},
		{"defaults fail own schema", func(t *testing.T, b string) {
			declareSchemas(t, b, map[string]string{ownKey: "own.json"})
			writeBundleFile(t, b, "own.json", strictSchema)
			writeDefaultsFile(t, b, `{"n":"text"}`)
		}, "config-defaults/settings.json: /n"},
		{"defaults pass own schema", func(t *testing.T, b string) {
			declareSchemas(t, b, map[string]string{ownKey: "own.json"})
			writeBundleFile(t, b, "own.json", strictSchema)
			writeDefaultsFile(t, b, `{"n":3}`)
		}, ""},
		{"defaults without a declared schema for the file", func(t *testing.T, b string) {
			declareSchemas(t, b, map[string]string{"templates.json": "t.json"})
			writeBundleFile(t, b, "t.json", strictSchema)
			writeDefaultsFile(t, b, `{"n":"text"}`)
		}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bundle := testBundle(t, "1.0.0")
			c.build(t, bundle)
			_, err := CheckBundle(context.Background(), bundle)
			if c.want == "" {
				if err != nil {
					t.Fatalf("want pass, got %v", err)
				}
				return
			}
			var content *ContentError
			if !errors.As(err, &content) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want content error containing %q, got %T %v", c.want, err, err)
			}
		})
	}
}

// The launcher's install path (`teamup install <folder>` calls
// InstallBundle after its own core checks) refuses a bundle whose declared
// schema is missing, before anything is published.
func TestSCHEMACHECKInstallRefusesMissingSchema(t *testing.T) {
	root := testProject(t)
	before, err := toolchain.Read(root)
	if err != nil {
		t.Fatal(err)
	}
	bundle := testBundle(t, "1.0.0")
	declareSchemas(t, bundle, map[string]string{ownKey: "schemas/own.json"})
	_, err = InstallBundle(context.Background(), root, bundle, Source{Kind: "local", Reference: bundle})
	var content *ContentError
	if !errors.As(err, &content) || !strings.Contains(err.Error(), "config_schemas "+ownKey+": schemas/own.json") {
		t.Fatalf("want content error naming the schema, got %T %v", err, err)
	}
	after, err := toolchain.Read(root)
	if err != nil || len(after.Plugins) != len(before.Plugins) || len(after.Plugins) != 0 {
		t.Fatalf("selection changed: %+v %v", after.Plugins, err)
	}
	entries, err := os.ReadDir(filepath.Join(root, ".teamup", "programs", "plugins"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("published artifacts: %v", entries)
	}
}
