package plugininstall

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeclaredConfigSchemasDuplicateDeclarationsFlagBothBundles(t *testing.T) {
	root := testProject(t)
	for _, id := range []string{"fixture.first", "fixture.second"} {
		bundle := testBundle(t, "1.0.0")
		path := filepath.Join(bundle, "manifest.json")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err = json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		doc["plugin_id"] = id
		doc["config_schemas"] = map[string]string{"templates.json": "schema.json"}
		data, _ = json.Marshal(doc)
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(bundle, "schema.json"), []byte(`{"type":"object"}`), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = InstallLocal(context.Background(), root, bundle); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := DeclaredConfigSchemas(root)
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries=%v %v", entries, err)
	}
	if entries[0].BundleID == entries[1].BundleID {
		t.Fatal("duplicate result did not name both bundles")
	}
	for _, entry := range entries {
		if !strings.Contains(entry.Problem, "more than one selected bundle declares templates.json") {
			t.Fatalf("bundle %s was not flagged: %+v", entry.BundleID, entry)
		}
	}
}

func TestDeclaredConfigSchemasUsesSelectedFilesWithoutEnablement(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	data, err := os.ReadFile(filepath.Join(bundle, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err = json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest["config_schemas"] = map[string]string{"templates.json": "schemas/templates.json"}
	data, _ = json.Marshal(manifest)
	if err = os.WriteFile(filepath.Join(bundle, "manifest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(bundle, "schemas"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(bundle, "schemas/templates.json"), []byte(`{"type":"object"}`), 0600); err != nil {
		t.Fatal(err)
	}
	selected, err := InstallLocal(context.Background(), root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	declarations, err := DeclaredConfigSchemas(root)
	if err != nil || len(declarations) != 1 || declarations[0].Problem != "" || declarations[0].File != "templates.json" {
		t.Fatalf("declarations=%+v, %v", declarations, err)
	}
	// There is no enabled service or database lookup in this route. A broken
	// selected bundle is a per-bundle diagnostic, even with no config file.
	if err = os.Chmod(filepath.Join(filepath.Dir(selected.ManifestPath), "schemas"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(filepath.Dir(selected.ManifestPath), "schemas/templates.json")); err != nil {
		t.Fatal(err)
	}
	declarations, err = DeclaredConfigSchemas(root)
	if err != nil || len(declarations) != 1 || declarations[0].Problem == "" {
		t.Fatalf("missing schema lost: %+v %v", declarations, err)
	}
}
