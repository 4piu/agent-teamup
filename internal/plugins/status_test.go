package plugins

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

// Titles follow the launched pin ahead of a selected update.
func TestPluginStatusDisplayName(t *testing.T) {
	for _, test := range []struct {
		name       string
		pinned     bool
		unreadable bool
		missing    bool
		want       string
	}{
		{name: "observed only", want: "Selected Service"},
		{name: "pinned before selected", pinned: true, want: "Fixture Service"},
		{name: "pinned with unreadable selection", pinned: true, unreadable: true, want: "Fixture Service"},
		{name: "unreadable selection", unreadable: true},
		{name: "missing selection", missing: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newProjectRepositoryFixture(t)
			ctx := context.Background()
			host, err := NewHost(fixture.repository, HostConfig{
				ProjectID: fixture.store.ProjectID(), SocketPath: filepath.Join(t.TempDir(), "teamup.sock"),
			})
			if err != nil {
				t.Fatal(err)
			}
			if test.pinned {
				registration, err := fixture.registry.Get(ctx, projectRepositoryPluginID)
				if err != nil {
					t.Fatal(err)
				}
				manifest, err := LoadManifest(fixture.manifest)
				if err != nil {
					t.Fatal(err)
				}
				fixture.repository.servicePins[projectRepositoryPluginID] = servicePin{
					registration: registration, manifest: manifest,
				}
			}
			selected, _ := writeRegistryTestManifest(t,
				testManagedBundleDirectory(fixture.registry.root, projectRepositoryPluginID, "2.0.0"),
				projectRepositoryPluginID, "2.0.0", "")
			mutateStatusManifest(t, selected, func(document map[string]any) {
				document["display_name"] = "Selected Service"
			})
			selectTestBundle(t, fixture.registry, selected)
			if test.unreadable {
				if err := os.WriteFile(selected, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if test.missing {
				if err := os.Remove(selected); err != nil {
					t.Fatal(err)
				}
			}
			status, err := host.Status(ctx, projectRepositoryPluginID)
			if err != nil {
				t.Fatal(err)
			}
			statuses, err := host.Statuses(ctx)
			if err != nil || len(statuses) != 1 {
				t.Fatalf("statuses = %#v, %v", statuses, err)
			}
			for _, status := range []PluginStatus{status, statuses[0]} {
				data, err := json.Marshal(status)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]any
				if err := json.Unmarshal(data, &fields); err != nil {
					t.Fatal(err)
				}
				value, present := fields["display_name"]
				if test.want == "" && present || test.want != "" && value != test.want {
					t.Fatalf("display_name = %#v (present %v), want %q", value, present, test.want)
				}
			}
		})
	}
}

func TestPluginStatusSourceKind(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	pluginID := projectRepositoryPluginID
	if _, err := fixture.repository.Enable(ctx, fixture.actor, pluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}

	assertSourceKind := func(t *testing.T, want string) {
		t.Helper()
		status, err := fixture.repository.Status(ctx, pluginID)
		if err != nil {
			t.Fatal(err)
		}
		statuses, err := fixture.repository.Statuses(ctx)
		if err != nil || len(statuses) != 1 || statuses[0].PluginID != pluginID {
			t.Fatalf("statuses = %#v, %v", statuses, err)
		}
		registrations, err := fixture.registry.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		rows := []any{status, statuses[0]}
		if want == "" {
			if len(registrations) != 0 {
				t.Fatalf("registrations = %#v, want an empty list", registrations)
			}
		} else {
			if len(registrations) != 1 || registrations[0].PluginID != pluginID {
				t.Fatalf("registrations = %#v, want %s", registrations, pluginID)
			}
			rows = append(rows, registrations[0])
		}
		for _, row := range rows {
			data, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			value, present := fields["source_kind"]
			if want == "" && present || want != "" && value != want {
				t.Errorf("%T source_kind = %#v (present %v), want %q", row, value, present, want)
			}
			if _, ok := row.(Registration); ok && fields["source"] != want {
				t.Errorf("registration source = %#v, want %q", fields["source"], want)
			}
		}
	}

	source := t.TempDir()
	for _, test := range []struct {
		kind, reference string
		archived        bool
	}{
		{kind: "dir", reference: source},
		{kind: "file", reference: filepath.Join(source, "bundle.tar.gz")},
		{kind: "local", reference: source},
		{kind: "url", reference: "https://example.com/bundle.tar.gz", archived: true},
		{kind: "release", reference: pluginID + "@1.0.0", archived: true},
		{kind: "upload", reference: "bundle.tar.gz", archived: true},
	} {
		t.Run(test.kind, func(t *testing.T) {
			if err := toolchain.Update(fixture.registry.root, func(doc *toolchain.Document) error {
				plugin := doc.Plugins[pluginID]
				plugin.Source, plugin.SourceRef = test.kind, test.reference
				plugin.Origin = toolchain.Origin{}
				plugin.ArchiveSHA256 = ""
				if test.archived {
					plugin.ArchiveSHA256 = plugin.BundleSHA256
				}
				doc.Plugins[pluginID] = plugin
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			assertSourceKind(t, test.kind)
		})
	}

	if _, err := fixture.repository.Disable(ctx, fixture.actor, pluginID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.registry.Unregister(ctx, pluginID); err != nil {
		t.Fatal(err)
	}
	t.Run("no toolchain entry", func(t *testing.T) { assertSourceKind(t, "") })
}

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
	path, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), ".teamup", "plugin"), "fixture.service", "1.0.0", "")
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
