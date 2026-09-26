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
		registration, _ := statusFixture(t, []string{"service.publish"})
		status := Evaluate(&registration, nil)
		if status.State != PluginStateRegistered || status.PluginID != registration.PluginID ||
			status.ObservedVersion != "1.0.0" || len(status.EffectivePermissions) != 0 {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("inactive with exact grant", func(t *testing.T) {
		registration, enablement := statusFixture(t, []string{"service.publish", "room.read", "bridge.messages"})
		status := Evaluate(&registration, &enablement)
		if status.State != PluginStateInactive || !status.Enabled ||
			!slicesEqual(status.EffectivePermissions, []Permission{PermissionBridgeMessages, PermissionRoomRead, PermissionServicePublish}) {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("unavailable registration", func(t *testing.T) {
		_, enablement := statusFixture(t, []string{"service.publish"})
		status := Evaluate(nil, &enablement)
		if status.State != PluginStateUnavailable {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("disabled tombstone is registered only", func(t *testing.T) {
		registration, enablement := statusFixture(t, []string{"service.publish"})
		enablement.Enabled = false
		enablement.DisabledAt = enablement.UpdatedAt.Add(time.Minute)
		enablement.UpdatedAt = enablement.DisabledAt
		enablement.StartupMode = StartupWithProject
		mutateStatusManifest(t, registration.ManifestPath, func(document map[string]any) {
			document["startup_modes"] = []string{"manual"}
			document["requested_permissions"] = []string{"service.publish", "events.read"}
		})
		refreshStatusRegistration(t, &registration)
		status := Evaluate(&registration, &enablement)
		if status.State != PluginStateRegistered || status.Enabled || status.EnablementRevision != enablement.Revision ||
			!slicesEqual(status.ApprovedPermissions, enablement.ApprovedPermissions) || len(status.EffectivePermissions) != 0 {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("missing manifest", func(t *testing.T) {
		registration, enablement := statusFixture(t, []string{"service.publish"})
		if err := os.Remove(registration.ManifestPath); err != nil {
			t.Fatal(err)
		}
		if status := Evaluate(&registration, &enablement); status.State != PluginStateUnavailable {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("incompatible protocol", func(t *testing.T) {
		registration, enablement := statusFixture(t, []string{"service.publish"})
		mutateStatusManifest(t, registration.ManifestPath, func(document map[string]any) {
			document["protocol"] = map[string]any{"min": 3, "max": 4}
		})
		refreshStatusRegistration(t, &registration)
		if status := Evaluate(&registration, &enablement); status.State != PluginStateIncompatible {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("incompatible identity", func(t *testing.T) {
		registration, enablement := statusFixture(t, []string{"service.publish"})
		mutateStatusManifest(t, registration.ManifestPath, func(document map[string]any) {
			document["plugin_id"] = "fixture.replaced"
		})
		refreshStatusRegistration(t, &registration)
		if status := Evaluate(&registration, &enablement); status.State != PluginStateIncompatible {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("incompatible startup", func(t *testing.T) {
		registration, enablement := statusFixture(t, []string{"service.publish"})
		enablement.StartupMode = StartupWithProject
		mutateStatusManifest(t, registration.ManifestPath, func(document map[string]any) {
			document["startup_modes"] = []string{"manual"}
		})
		refreshStatusRegistration(t, &registration)
		if status := Evaluate(&registration, &enablement); status.State != PluginStateIncompatible {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("malformed manifest", func(t *testing.T) {
		registration, enablement := statusFixture(t, []string{"service.publish"})
		if err := os.WriteFile(registration.ManifestPath, []byte(`{"manifest_version":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if status := Evaluate(&registration, &enablement); status.State != PluginStateUnavailable {
			t.Fatalf("status = %#v", status)
		}
	})
}

func TestEvaluatePermissionExpansionAndContraction(t *testing.T) {
	t.Run("expansion needs access", func(t *testing.T) {
		registration, enablement := statusFixture(t, []string{"service.publish"})
		mutateStatusManifest(t, registration.ManifestPath, func(document map[string]any) {
			document["requested_permissions"] = []string{"service.publish", "events.read"}
		})
		refreshStatusRegistration(t, &registration)
		status := Evaluate(&registration, &enablement)
		if status.State != PluginStateNeedsAccess || len(status.EffectivePermissions) != 0 {
			t.Fatalf("status = %#v", status)
		}
	})

	t.Run("contraction narrows effective access", func(t *testing.T) {
		registration, enablement := statusFixture(t, []string{"service.publish", "room.read"})
		mutateStatusManifest(t, registration.ManifestPath, func(document map[string]any) {
			document["requested_permissions"] = []string{"service.publish"}
		})
		refreshStatusRegistration(t, &registration)
		status := Evaluate(&registration, &enablement)
		if status.State != PluginStateInactive ||
			!slicesEqual(status.EffectivePermissions, []Permission{PermissionServicePublish}) ||
			!slicesEqual(status.ApprovedPermissions, []Permission{PermissionRoomRead, PermissionServicePublish}) {
			t.Fatalf("status = %#v", status)
		}
	})
}

func TestEvaluateCompatibleReplacementKeepsEnablement(t *testing.T) {
	registration, enablement := statusFixture(t, []string{"service.publish"})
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
	registration, enablement := statusFixture(t, []string{"service.publish"})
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
	registration, enablement := statusFixture(t, []string{"service.publish", "room.read"})
	manifest, err := LoadManifest(registration.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateEnablementAgainst(enablement, registration, manifest); err != nil {
		t.Fatal(err)
	}
	enablement.ApprovedPermissions = []Permission{PermissionServicePublish}
	if err := ValidateEnablementAgainst(enablement, registration, manifest); err == nil {
		t.Fatal("partial current grant was accepted")
	}
}

func statusFixture(t *testing.T, permissions []string) (Registration, Enablement) {
	t.Helper()
	path, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "plugin"), "fixture.service", "1.0.0", "")
	mutateStatusManifest(t, path, func(document map[string]any) {
		document["requested_permissions"] = permissions
	})
	manifest, err := LoadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0).UTC()
	registration := registrationFromManifest(manifest, now)
	refreshStatusRegistration(t, &registration)
	enablement := Enablement{
		PluginID: manifest.PluginID, ComponentKind: manifest.ComponentKind, ServiceID: testServiceID,
		StartupMode: StartupManual, ApprovedPermissions: CanonicalPermissions(manifest.RequestedPermissions),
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
