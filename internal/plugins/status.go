package plugins

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// PluginState is a process-independent registration/enablement state. Runtime
// activity will refine inactive in the process-host checkpoint.
type PluginState string

const (
	PluginStateRegistered   PluginState = "registered"
	PluginStateInactive     PluginState = "inactive"
	PluginStateActive       PluginState = "active"
	PluginStateUnavailable  PluginState = "unavailable"
	PluginStateIncompatible PluginState = "incompatible"
	PluginStateNeedsAccess  PluginState = "needs_access"
)

// PluginStatus is the result of resolving project enablement through the
// user's current registration and rereading that manifest.
type PluginStatus struct {
	State                    PluginState         `json:"state"`
	PluginID                 string              `json:"plugin_id,omitempty"`
	ComponentKind            ComponentKind       `json:"component_kind,omitempty"`
	ServiceID                string              `json:"service_id,omitempty"`
	ManifestPath             string              `json:"manifest_path,omitempty"`
	ObservedVersion          string              `json:"observed_version,omitempty"`
	Enabled                  bool                `json:"enabled"`
	StartupMode              StartupMode         `json:"startup_mode,omitempty"`
	ConfigPath               string              `json:"config_path,omitempty"`
	RequestedPermissions     []Permission        `json:"requested_permissions"`
	ApprovedPermissions      []Permission        `json:"approved_permissions"`
	EffectivePermissions     []Permission        `json:"effective_permissions"`
	RequestedManagedAdapters []ManagedAdapter    `json:"requested_managed_adapters"`
	ApprovedManagedAdapters  []ManagedAdapter    `json:"approved_managed_adapters"`
	EffectiveManagedAdapters []ManagedAdapter    `json:"effective_managed_adapters"`
	RegistrationRevision     int64               `json:"registration_revision,omitempty"`
	EnablementRevision       int64               `json:"enablement_revision,omitempty"`
	RegistrationChanged      bool                `json:"registration_changed,omitempty"`
	ResourceDisclosures      json.RawMessage     `json:"resource_disclosures,omitempty"`
	RuntimeState             RuntimeState        `json:"runtime_state,omitempty"`
	RuntimeGeneration        uint64              `json:"runtime_generation,omitempty"`
	RuntimeStartedAt         *time.Time          `json:"runtime_started_at,omitempty"`
	RuntimeExitedAt          *time.Time          `json:"runtime_exited_at,omitempty"`
	LastFailure              string              `json:"last_failure,omitempty"`
	ServiceAvailability      ServiceAvailability `json:"service_availability,omitempty"`
	HealthPublishedAt        *time.Time          `json:"health_published_at,omitempty"`
	HealthFreshUntil         *time.Time          `json:"health_fresh_until,omitempty"`
}

// Evaluate resolves current disk state without launching or contacting a
// plugin. Missing or unsafe files are unavailable; identity, kind, protocol,
// and selected-startup mismatches are incompatible; permission expansion
// requires fresh owner approval.
func Evaluate(registration *Registration, enablement *Enablement) PluginStatus {
	status := statusFromInputs(registration, enablement)
	if registration == nil {
		status.State = PluginStateUnavailable
		return status
	}
	if err := validateRegistrationValue(*registration); err != nil {
		status.State = PluginStateUnavailable
		return status
	}
	manifest, err := loadSelectedManifest(*registration, true)
	if err != nil {
		status.State = PluginStateUnavailable
		return status
	}
	return evaluateResolvedManifest(*registration, valueOrZero(enablement), manifest)
}

func evaluateResolvedManifest(registration Registration, enablement Enablement, manifest Manifest) PluginStatus {
	var enablementPointer *Enablement
	if enablement.PluginID != "" {
		enablementPointer = &enablement
	}
	status := statusFromInputs(&registration, enablementPointer)
	status.ManifestPath = manifest.Path
	status.ObservedVersion = manifest.PluginVersion
	status.RequestedPermissions = CanonicalPermissions(manifest.RequestedPermissions)
	status.RequestedManagedAdapters = append([]ManagedAdapter{}, manifest.ManagedAdapters...)
	status.ResourceDisclosures = append(json.RawMessage(nil), manifest.ResourceDisclosures...)
	if !manifestIdentityCompatible(manifest, registration, enablementPointer) ||
		manifest.Protocol.Min > PluginProtocolVersion || manifest.Protocol.Max < PluginProtocolVersion {
		status.State = PluginStateIncompatible
		return status
	}
	if enablementPointer == nil {
		status.State = PluginStateRegistered
		return status
	}
	if err := ValidateEnablement(enablement); err != nil {
		status.State = PluginStateIncompatible
		return status
	}
	if !enablement.Enabled {
		status.State = PluginStateRegistered
		return status
	}
	if !startupModePresent(manifest.StartupModes, enablement.StartupMode) {
		status.State = PluginStateIncompatible
		return status
	}
	effective, permitted := EffectivePermissions(manifest.RequestedPermissions, enablement.ApprovedPermissions)
	if !permitted {
		status.State = PluginStateNeedsAccess
		return status
	}
	if !managedAdaptersSubset(manifest.ManagedAdapters, enablement.ApprovedManagedAdapters) {
		status.State = PluginStateNeedsAccess
		return status
	}
	status.EffectivePermissions = effective
	status.EffectiveManagedAdapters = append([]ManagedAdapter{}, manifest.ManagedAdapters...)
	status.State = PluginStateInactive
	return status
}

func valueOrZero[T any](value *T) T {
	if value == nil {
		var zero T
		return zero
	}
	return *value
}

// PermissionsSubset reports whether every requested permission is present in
// the stored approval ceiling. Inputs are treated as sets.
func PermissionsSubset(requested, approved []Permission) bool {
	if !validPermissionSet(requested) || !validPermissionSet(approved) {
		return false
	}
	ceiling := make(map[Permission]struct{}, len(approved))
	for _, permission := range approved {
		ceiling[permission] = struct{}{}
	}
	for _, permission := range requested {
		if _, present := ceiling[permission]; !present {
			return false
		}
	}
	return true
}

// EffectivePermissions returns exactly the current request in canonical order
// when it fits under the stored ceiling. The false result must prevent startup.
func EffectivePermissions(requested, approved []Permission) ([]Permission, bool) {
	if !PermissionsSubset(requested, approved) {
		return nil, false
	}
	return CanonicalPermissions(requested), true
}

func managedAdaptersSubset(requested, approved []ManagedAdapter) bool {
	if len(requested) == 0 {
		return true
	}
	if len(requested) > len(approved) {
		return false
	}
	approvedSet := make(map[ManagedAdapter]struct{}, len(approved))
	for _, adapter := range approved {
		approvedSet[adapter] = struct{}{}
	}
	for _, adapter := range requested {
		if _, exists := approvedSet[adapter]; !exists {
			return false
		}
	}
	return true
}

func statusFromInputs(registration *Registration, enablement *Enablement) PluginStatus {
	status := PluginStatus{
		RequestedPermissions: []Permission{}, ApprovedPermissions: []Permission{}, EffectivePermissions: []Permission{},
		RequestedManagedAdapters: []ManagedAdapter{}, ApprovedManagedAdapters: []ManagedAdapter{}, EffectiveManagedAdapters: []ManagedAdapter{},
	}
	if registration != nil {
		status.PluginID = registration.PluginID
		status.ComponentKind = registration.ComponentKind
		status.ManifestPath = registration.ManifestPath
		status.ObservedVersion = registration.ObservedVersion
		status.RegistrationRevision = registration.Revision
		status.RequestedPermissions = CanonicalPermissions(registration.RequestedPermissions)
		status.RequestedManagedAdapters = append([]ManagedAdapter{}, registration.ManagedAdapters...)
		status.ResourceDisclosures = append(json.RawMessage(nil), registration.ResourceDisclosures...)
	}
	if enablement != nil {
		status.PluginID = enablement.PluginID
		status.ComponentKind = enablement.ComponentKind
		status.Enabled = enablement.Enabled
		status.StartupMode = enablement.StartupMode
		status.ServiceID = enablement.ServiceID
		status.ConfigPath = enablement.ConfigPath
		status.ApprovedPermissions = append([]Permission{}, enablement.ApprovedPermissions...)
		status.ApprovedManagedAdapters = append([]ManagedAdapter{}, enablement.ApprovedManagedAdapters...)
		status.EnablementRevision = enablement.Revision
		if registration == nil {
			status.ManifestPath = enablement.RegistrationPath
			status.RegistrationChanged = true
		} else {
			status.RegistrationChanged = registration.ManifestPath != enablement.RegistrationPath ||
				registration.Revision != enablement.RegistrationRevision
		}
	}
	return status
}

func validPermissionSet(permissions []Permission) bool {
	if permissions == nil || len(permissions) > MaxPermissions {
		return false
	}
	seen := make(map[Permission]struct{}, len(permissions))
	for _, permission := range permissions {
		switch permission {
		case PermissionServicePublish, PermissionServiceCommands, PermissionRoomRead, PermissionEventsRead, PermissionBridgeMessages:
		default:
			return false
		}
		if _, duplicate := seen[permission]; duplicate {
			return false
		}
		seen[permission] = struct{}{}
	}
	return true
}

func manifestIdentityCompatible(manifest Manifest, registration Registration, enablement *Enablement) bool {
	if manifest.PluginID != registration.PluginID || manifest.ComponentKind != registration.ComponentKind {
		return false
	}
	if enablement == nil {
		return true
	}
	return enablement.PluginID == registration.PluginID && enablement.ComponentKind == registration.ComponentKind
}

func decodeManifestIgnoringProtocolCompatibility(data []byte) (Manifest, error) {
	if err := rejectDuplicateNames(data); err != nil {
		return Manifest{}, err
	}
	if err := validateRequiredFields(data); err != nil {
		return Manifest{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var manifest Manifest
	if err := decoder.Decode(&manifest); err != nil {
		return Manifest{}, fmt.Errorf("decode strict JSON: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Manifest{}, errors.New("manifest contains trailing JSON")
	}
	protocol := manifest.Protocol
	if protocol.Min < 1 || protocol.Max < protocol.Min {
		return Manifest{}, errors.New("protocol range is invalid")
	}
	manifest.Protocol = ProtocolRange{Min: PluginProtocolVersion, Max: PluginProtocolVersion}
	if err := validateManifest(&manifest); err != nil {
		return Manifest{}, err
	}
	manifest.Protocol = protocol
	return manifest, nil
}
