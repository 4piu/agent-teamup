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
)

// PluginStatus is the result of resolving project enablement through the
// user's current registration and rereading that manifest.
type PluginStatus struct {
	State              PluginState   `json:"state"`
	PluginID           string        `json:"plugin_id,omitempty"`
	DisplayName        string        `json:"display_name,omitempty"`
	ComponentKind      ComponentKind `json:"component_kind,omitempty"`
	ServiceID          string        `json:"service_id,omitempty"`
	ManifestPath       string        `json:"manifest_path,omitempty"`
	SourceKind         string        `json:"source_kind,omitempty"`
	ObservedVersion    string        `json:"observed_version,omitempty"`
	PinnedVersion      string        `json:"pinned_version,omitempty"`
	PinnedManifestPath string        `json:"pinned_manifest_path,omitempty"`
	RunningVersion     string        `json:"running_version,omitempty"`
	// RestartNeeded means the selected bundle differs from the launched one;
	// a plugin restart applies it.
	RestartNeeded        bool             `json:"restart_needed"`
	Enabled              bool             `json:"enabled"`
	ConfigPath           string           `json:"config_path,omitempty"`
	ManagedAdapters      []ManagedAdapter `json:"managed_adapters"`
	RegistrationRevision int64            `json:"registration_revision,omitempty"`
	EnablementRevision   int64            `json:"enablement_revision,omitempty"`
	RegistrationChanged  bool             `json:"registration_changed,omitempty"`
	ResourceDisclosures  json.RawMessage  `json:"resource_disclosures,omitempty"`
	RuntimeState         RuntimeState     `json:"runtime_state,omitempty"`
	// RuntimeReason qualifies RuntimeState; stop_unconfirmed means the old
	// process was not proven gone, so nothing was started in its place.
	RuntimeReason       string              `json:"runtime_reason,omitempty"`
	RuntimeStartedAt    *time.Time          `json:"runtime_started_at,omitempty"`
	RuntimeExitedAt     *time.Time          `json:"runtime_exited_at,omitempty"`
	LastFailure         string              `json:"last_failure,omitempty"`
	ServiceAvailability ServiceAvailability `json:"service_availability,omitempty"`
	HealthPublishedAt   *time.Time          `json:"health_published_at,omitempty"`
	HealthFreshUntil    *time.Time          `json:"health_fresh_until,omitempty"`
}

// Evaluate resolves current disk state without launching or contacting a
// plugin. Missing or unsafe files are unavailable; identity, kind, protocol,
// or protocol mismatch is incompatible.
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
	status.DisplayName = manifest.DisplayName
	status.ManifestPath = manifest.Path
	status.ObservedVersion = manifest.PluginVersion
	status.ManagedAdapters = append([]ManagedAdapter{}, manifest.ManagedAdapters...)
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

func statusFromInputs(registration *Registration, enablement *Enablement) PluginStatus {
	status := PluginStatus{ManagedAdapters: []ManagedAdapter{}}
	if registration != nil {
		status.PluginID = registration.PluginID
		status.ComponentKind = registration.ComponentKind
		status.ManifestPath = registration.ManifestPath
		status.SourceKind = registration.Source
		status.ObservedVersion = registration.ObservedVersion
		status.RegistrationRevision = registration.Revision
		status.ManagedAdapters = append([]ManagedAdapter{}, registration.ManagedAdapters...)
		status.ResourceDisclosures = append(json.RawMessage(nil), registration.ResourceDisclosures...)
	}
	if enablement != nil {
		status.PluginID = enablement.PluginID
		status.ComponentKind = enablement.ComponentKind
		status.Enabled = enablement.Enabled
		status.ServiceID = enablement.ServiceID
		status.ConfigPath = enablement.ConfigPath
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
