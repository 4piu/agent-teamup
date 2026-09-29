package plugins

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestEvaluateRegistrationAndEnablementStates(t *testing.T) {
	t.Run("registered", func(t *testing.T) {
		registration, _ := statusFixture(t)
		status := Evaluate(&registration, nil)
		if status.State != PluginStateRegistered || status.PluginID != registration.PluginID ||
			status.ObservedVersion != "1.0.0" {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("inactive when enabled", func(t *testing.T) {
		registration, enablement := statusFixture(t)
		status := Evaluate(&registration, &enablement)
		if status.State != PluginStateInactive || !status.Enabled {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("unavailable registration", func(t *testing.T) {
		_, enablement := statusFixture(t)
		status := Evaluate(nil, &enablement)
		if status.State != PluginStateUnavailable {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("disabled tombstone is registered only", func(t *testing.T) {
		registration, enablement := statusFixture(t)
		enablement.Enabled = false
		enablement.DisabledAt = enablement.UpdatedAt.Add(time.Minute)
		enablement.UpdatedAt = enablement.DisabledAt
		status := Evaluate(&registration, &enablement)
		if status.State != PluginStateRegistered || status.Enabled || status.EnablementRevision != enablement.Revision {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("missing manifest", func(t *testing.T) {
		registration, enablement := statusFixture(t)
		if err := os.Remove(registration.ManifestPath); err != nil {
			t.Fatal(err)
		}
		if status := Evaluate(&registration, &enablement); status.State != PluginStateUnavailable {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("incompatible protocol", func(t *testing.T) {
		registration, enablement := statusFixture(t)
		mutateStatusManifest(t, registration.ManifestPath, func(document map[string]any) {
			document["protocol"] = map[string]any{"min": 3, "max": 4}
		})
		refreshStatusRegistration(t, &registration)
		if status := Evaluate(&registration, &enablement); status.State != PluginStateIncompatible {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("incompatible identity", func(t *testing.T) {
		registration, enablement := statusFixture(t)
		mutateStatusManifest(t, registration.ManifestPath, func(document map[string]any) {
			document["plugin_id"] = "fixture.replaced"
		})
		refreshStatusRegistration(t, &registration)
		if status := Evaluate(&registration, &enablement); status.State != PluginStateIncompatible {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("malformed manifest", func(t *testing.T) {
		registration, enablement := statusFixture(t)
		if err := os.WriteFile(registration.ManifestPath, []byte(`{"manifest_version":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if status := Evaluate(&registration, &enablement); status.State != PluginStateUnavailable {
			t.Fatalf("status = %#v", status)
		}
	})
}

func TestEvaluateCompatibleReplacementKeepsEnablement(t *testing.T) {
	registration, enablement := statusFixture(t)
	replacementPath, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "replacement"), registration.PluginID, "2.0.0", "")
	manifest, err := LoadManifest(replacementPath)
	if err != nil {
		t.Fatal(err)
	}
	replacement := registrationFromManifest(manifest, registration.RegisteredAt)
	refreshStatusRegistration(t, &replacement)
	replacement.Revision = registration.Revision + 1
	replacement.RegisteredAt = registration.RegisteredAt
	replacement.UpdatedAt = registration.UpdatedAt.Add(time.Minute)
	status := Evaluate(&replacement, &enablement)
	if status.State != PluginStateInactive || !status.RegistrationChanged || status.ObservedVersion != "2.0.0" {
		t.Fatalf("status = %#v", status)
	}
}

func TestEvaluateReportsCurrentResourceDisclosures(t *testing.T) {
	registration, enablement := statusFixture(t)
	mutateStatusManifest(t, registration.ManifestPath, func(document map[string]any) {
		document["resource_disclosures"] = map[string]any{"network": "current value"}
	})
	refreshStatusRegistration(t, &registration)
	status := Evaluate(&registration, &enablement)
	if !json.Valid(status.ResourceDisclosures) || string(status.ResourceDisclosures) != `{"network":"current value"}` {
		t.Fatalf("resource disclosures = %s", status.ResourceDisclosures)
	}
}

func TestValidateEnablementAgainstCurrentManifest(t *testing.T) {
	registration, enablement := statusFixture(t)
	manifest, err := LoadManifest(registration.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateEnablementAgainst(enablement, registration, manifest); err != nil {
		t.Fatal(err)
	}
	enablement.RegistrationRevision++
	if err := ValidateEnablementAgainst(enablement, registration, manifest); err == nil {
		t.Fatal("stale registration revision was accepted")
	}
}

func statusFixture(t *testing.T) (Registration, Enablement) {
	t.Helper()
	path, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "plugin"), "fixture.service", "1.0.0", "")
	manifest, err := LoadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0).UTC()
	registration := registrationFromManifest(manifest, now)
	refreshStatusRegistration(t, &registration)
	enablement := Enablement{
		PluginID: manifest.PluginID, ComponentKind: manifest.ComponentKind, ServiceID: testServiceID,
		RegistrationPath: registration.ManifestPath, RegistrationRevision: registration.Revision,
		Revision: 1, EnabledAt: now, UpdatedAt: now,
		Enabled: true,
	}
	return registration, enablement
}

func refreshStatusRegistration(t *testing.T, registration *Registration) {
	t.Helper()
	manifestSHA, err := toolchain.SHA256File(registration.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := LoadManifest(registration.ManifestPath)
	if err != nil {
		// Some status tests deliberately select a protocol-incompatible manifest.
		manifest, _, err = loadManifestSnapshot(registration.ManifestPath, true)
		if err != nil {
			t.Fatal(err)
		}
	}
	executableSHA, err := toolchain.SHA256File(manifest.Entrypoint.Executable)
	if err != nil {
		t.Fatal(err)
	}
	registration.Source = "local"
	registration.ManifestSHA256 = manifestSHA
	registration.ExecutableSHA256 = executableSHA
	registration.BundleSHA256, err = toolchain.BundleDigest(filepath.Dir(registration.ManifestPath))
	if err != nil {
		t.Fatal(err)
	}
}

func mutateStatusManifest(t *testing.T, path string, mutate func(map[string]any)) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	mutate(document)
	data, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
