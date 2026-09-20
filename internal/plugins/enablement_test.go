package plugins

import (
	"strings"
	"testing"
	"time"
)

const testServiceID = "svc_00000000000000000000000000"

func validTestEnablement() Enablement {
	now := time.Unix(1_700_000_000, 0).UTC()
	return Enablement{
		PluginID:             "fixture.service",
		ComponentKind:        ComponentService,
		ServiceID:            testServiceID,
		StartupMode:          StartupManual,
		ApprovedPermissions:  []Permission{PermissionRoomRead, PermissionServicePublish},
		ConfigPath:           "/tmp/fixture-service/config.json",
		RegistrationPath:     "/tmp/fixture-service/plugin.json",
		RegistrationRevision: 2,
		Revision:             3,
		Enabled:              true,
		EnabledAt:            now,
		UpdatedAt:            now.Add(time.Minute),
	}
}

func TestValidateEnablementAcceptsCanonicalPersistedValue(t *testing.T) {
	enablement := validTestEnablement()
	if err := ValidateEnablement(enablement); err != nil {
		t.Fatal(err)
	}
	if got := CanonicalPermissions([]Permission{PermissionServicePublish, PermissionEventsRead, PermissionRoomRead}); !slicesEqual(got, []Permission{PermissionEventsRead, PermissionRoomRead, PermissionServicePublish}) {
		t.Fatalf("canonical permissions = %q", got)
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
		{"with project client", func(value *Enablement) {
			value.ComponentKind, value.ServiceID, value.StartupMode = ComponentClient, "", StartupWithProject
			value.ApprovedPermissions = []Permission{}
		}, "with_project"},
		{"client service id", func(value *Enablement) {
			value.ComponentKind = ComponentClient
			value.ApprovedPermissions = []Permission{}
		}, "service_id"},
		{"nil permissions", func(value *Enablement) { value.ApprovedPermissions = nil }, "approved_permissions"},
		{"unordered permissions", func(value *Enablement) {
			value.ApprovedPermissions = []Permission{PermissionServicePublish, PermissionRoomRead}
		}, "uniquely sorted"},
		{"missing publish", func(value *Enablement) {
			value.ApprovedPermissions = []Permission{PermissionRoomRead}
		}, "service.publish"},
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
			value := validTestEnablement()
			test.edit(&value)
			if err := ValidateEnablement(value); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want containing %q", err, test.want)
			}
		})
	}
}

func TestPermissionCeilingAndEffectiveAllowlist(t *testing.T) {
	approved := []Permission{PermissionEventsRead, PermissionRoomRead, PermissionServicePublish}
	requested := []Permission{PermissionServicePublish, PermissionRoomRead}
	if !PermissionsSubset(requested, approved) {
		t.Fatal("current request should fit under approval ceiling")
	}
	effective, ok := EffectivePermissions(requested, approved)
	if !ok || !slicesEqual(effective, []Permission{PermissionRoomRead, PermissionServicePublish}) {
		t.Fatalf("effective = %q, ok = %v", effective, ok)
	}
	effective[0] = PermissionEventsRead
	if requested[0] != PermissionServicePublish {
		t.Fatal("effective permissions alias caller input")
	}
	if effective, ok = EffectivePermissions(append(requested, PermissionServiceCommands), approved); ok || effective != nil {
		t.Fatalf("expanded request effective = %q, ok = %v", effective, ok)
	}
	if PermissionsSubset([]Permission{"unknown"}, []Permission{"unknown"}) ||
		PermissionsSubset([]Permission{PermissionRoomRead, PermissionRoomRead}, approved) {
		t.Fatal("invalid permission set was accepted")
	}
}
