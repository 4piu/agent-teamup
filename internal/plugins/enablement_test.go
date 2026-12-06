package plugins

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testServiceID = "svc_00000000000000000000000000"

func validTestEnablement(t *testing.T) Enablement {
	t.Helper()
	root := t.TempDir()
	now := time.Unix(1_700_000_000, 0).UTC()
	return Enablement{
		PluginID:             "fixture.service",
		ComponentKind:        ComponentService,
		ServiceID:            testServiceID,
		ConfigPath:           filepath.Join(root, "config.json"),
		RegistrationPath:     filepath.Join(root, "plugin.json"),
		RegistrationRevision: 2,
		Revision:             3,
		Enabled:              true,
		EnabledAt:            now,
		UpdatedAt:            now.Add(time.Minute),
	}
}

func TestValidateEnablementAcceptsCanonicalPersistedValue(t *testing.T) {
	enablement := validTestEnablement(t)
	if err := ValidateEnablement(enablement); err != nil {
		t.Fatal(err)
	}
}

func TestValidateEnablementRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Enablement)
		want string
	}{
		{"plugin id", func(value *Enablement) { value.PluginID = "BAD" }, "plugin_id"},
		{"service id", func(value *Enablement) { value.ServiceID = "svc_short" }, "service_id"},
		{"kind", func(value *Enablement) { value.ComponentKind = "asset" }, "component_kind"},
		{"client enablement", func(value *Enablement) {
			value.ComponentKind, value.ServiceID = ComponentClient, ""
		}, "without project enablement"},
		{"relative config", func(value *Enablement) { value.ConfigPath = "config.json" }, "config_path"},
		{"dirty config", func(value *Enablement) { value.ConfigPath = "/tmp/plugin/../config.json" }, "config_path"},
		{"relative registration", func(value *Enablement) { value.RegistrationPath = "plugin.json" }, "registration_path"},
		{"long registration", func(value *Enablement) {
			value.RegistrationPath = "/" + strings.Repeat("a", MaxPluginPathBytes)
		}, "registration_path"},
		{"registration revision", func(value *Enablement) { value.RegistrationRevision = 0 }, "registration_revision"},
		{"revision", func(value *Enablement) { value.Revision = 0 }, "revision"},
		{"zero enabled at", func(value *Enablement) { value.EnabledAt = time.Time{} }, "timestamps"},
		{"updated before enabled", func(value *Enablement) { value.UpdatedAt = value.EnabledAt.Add(-time.Second) }, "timestamps"},
		{"enabled with disabled at", func(value *Enablement) { value.DisabledAt = value.UpdatedAt }, "zero disabled_at"},
		{"disabled without timestamp", func(value *Enablement) { value.Enabled = false }, "disabled_at"},
		{"disabled before enabled", func(value *Enablement) {
			value.Enabled = false
			value.DisabledAt = value.EnabledAt.Add(-time.Second)
		}, "disabled_at"},
		{"updated before disabled", func(value *Enablement) {
			value.Enabled = false
			value.DisabledAt = value.UpdatedAt.Add(time.Second)
		}, "disabled_at"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			value := validTestEnablement(t)
			test.edit(&value)
			if err := ValidateEnablement(value); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want containing %q", err, test.want)
			}
		})
	}
}
