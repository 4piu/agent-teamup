//go:build linux

package conformance

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestR6ExternalPluginRegistrationCheckpoint(t *testing.T) {
	root := t.TempDir()
	teamup := filepath.Join(root, "teamup")
	pluginDirectory := filepath.Join(root, "fixture-plugin")
	if err := os.Mkdir(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, "..", teamup, "./cmd/teamup")
	buildBinary(t, "fixture-plugin", filepath.Join(pluginDirectory, "teamup-fixture-plugin"), ".")
	manifestData, err := os.ReadFile(filepath.Join("fixture-plugin", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "started")
	environment := append(os.Environ(),
		"HOME="+filepath.Join(root, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"TEAMUP_FIXTURE_STARTED_FILE="+marker,
	)

	register := exec.Command(teamup, "plugin", "register", manifestPath, "--json")
	register.Env = environment
	output, err := register.CombinedOutput()
	if err != nil {
		t.Fatalf("register external fixture: %v\n%s", err, output)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("registration executed external fixture: %v", err)
	}
	var envelope struct {
		Operation string `json:"operation"`
		Outcome   string `json:"outcome"`
		Plugin    struct {
			PluginID     string `json:"plugin_id"`
			ManifestPath string `json:"manifest_path"`
		} `json:"plugin"`
	}
	if err := json.Unmarshal(output, &envelope); err != nil {
		t.Fatalf("register JSON: %v\n%s", err, output)
	}
	if envelope.Operation != "plugin.register" || envelope.Outcome != "succeeded" ||
		envelope.Plugin.PluginID != "fixture.service" || envelope.Plugin.ManifestPath != manifestPath {
		t.Fatalf("register envelope = %#v", envelope)
	}

	unregister := exec.Command(teamup, "plugin", "unregister", "fixture.service", "--json")
	unregister.Env = environment
	if output, err := unregister.CombinedOutput(); err != nil {
		t.Fatalf("unregister external fixture: %v\n%s", err, output)
	}
	for _, path := range []string{manifestPath, filepath.Join(pluginDirectory, "teamup-fixture-plugin")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("unregister removed external file %s: %v", path, err)
		}
	}
}
