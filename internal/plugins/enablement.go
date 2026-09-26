package plugins

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

const MaxPluginPathBytes = 4096

// Enablement is the revisioned project-owned authorization for one plugin.
// ApprovedPermissions is a canonical, sorted ceiling: activation narrows it to
// the current manifest request and never grows it implicitly.
type Enablement struct {
	PluginID                string           `json:"plugin_id"`
	ComponentKind           ComponentKind    `json:"component_kind"`
	ServiceID               string           `json:"service_id,omitempty"`
	StartupMode             StartupMode      `json:"startup_mode"`
	ApprovedPermissions     []Permission     `json:"approved_permissions"`
	ApprovedManagedAdapters []ManagedAdapter `json:"approved_managed_adapters"`
	ConfigPath              string           `json:"config_path,omitempty"`
	RegistrationPath        string           `json:"registration_path"`
	RegistrationRevision    int64            `json:"registration_revision"`
	Revision                int64            `json:"revision"`
	Enabled                 bool             `json:"enabled"`
	EnabledAt               time.Time        `json:"enabled_at"`
	DisabledAt              time.Time        `json:"disabled_at,omitempty"`
	UpdatedAt               time.Time        `json:"updated_at"`
}

// ValidateEnablement validates the canonical persisted form. It deliberately
// does not inspect plugin-owned configuration contents or execute plugin code.
func ValidateEnablement(enablement Enablement) error {
	if err := validateIdentifier(enablement.PluginID, MaxPluginIDBytes); err != nil {
		return fmt.Errorf("plugin_id: %w", err)
	}
	switch enablement.ComponentKind {
	case ComponentService:
		if err := identity.Validate(enablement.ServiceID, "svc"); err != nil {
			return fmt.Errorf("service_id: %w", err)
		}
	case ComponentConnector:
		if enablement.ServiceID != "" {
			return errors.New("service_id is supported only for services")
		}
	case ComponentClient:
		return errors.New("client components are registered and launched without project enablement")
	default:
		return fmt.Errorf("unsupported component_kind %q", enablement.ComponentKind)
	}
	if err := validateEnabledStartupMode(enablement.ComponentKind, enablement.StartupMode); err != nil {
		return err
	}
	if err := validatePermissions(enablement.ComponentKind, enablement.ApprovedPermissions); err != nil {
		return fmt.Errorf("approved_permissions: %w", err)
	}
	if !strictlySortedPermissions(enablement.ApprovedPermissions) {
		return errors.New("approved_permissions must be uniquely sorted")
	}
	if err := validateManagedAdapters(enablement.ComponentKind, enablement.ApprovedManagedAdapters); err != nil {
		return fmt.Errorf("approved_managed_adapters: %w", err)
	}
	if enablement.ComponentKind == ComponentService &&
		!permissionPresent(enablement.ApprovedPermissions, PermissionServicePublish) {
		return errors.New("service approved_permissions must include service.publish")
	}
	if enablement.ConfigPath != "" {
		if err := validateCanonicalPluginPath(enablement.ConfigPath); err != nil {
			return fmt.Errorf("config_path: %w", err)
		}
	}
	if err := validateCanonicalPluginPath(enablement.RegistrationPath); err != nil {
		return fmt.Errorf("registration_path: %w", err)
	}
	if enablement.RegistrationRevision < 1 {
		return errors.New("registration_revision must be positive")
	}
	if enablement.Revision < 1 {
		return errors.New("revision must be positive")
	}
	if enablement.EnabledAt.IsZero() || enablement.UpdatedAt.IsZero() || enablement.UpdatedAt.Before(enablement.EnabledAt) {
		return errors.New("enablement timestamps are invalid")
	}
	if enablement.Enabled {
		if !enablement.DisabledAt.IsZero() {
			return errors.New("enabled plugin must have a zero disabled_at")
		}
	} else if enablement.DisabledAt.IsZero() || enablement.DisabledAt.Before(enablement.EnabledAt) ||
		enablement.UpdatedAt.Before(enablement.DisabledAt) {
		return errors.New("disabled plugin must have a chronological disabled_at")
	}
	return nil
}

// ValidateEnablementAgainst checks the invariant required when an owner
// explicitly enables a current registration. A later manifest contraction is
// handled by Evaluate and does not mutate the stored approval ceiling.
func ValidateEnablementAgainst(enablement Enablement, registration Registration, manifest Manifest) error {
	if err := ValidateEnablement(enablement); err != nil {
		return err
	}
	if !enablement.Enabled {
		return errors.New("cannot enable a disabled tombstone")
	}
	if err := validateRegistrationValue(registration); err != nil {
		return fmt.Errorf("registration: %w", err)
	}
	validatedManifest := manifest
	if err := validateManifest(&validatedManifest); err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	if err := validateCanonicalPluginPath(manifest.Path); err != nil {
		return fmt.Errorf("manifest path: %w", err)
	}
	if enablement.PluginID != registration.PluginID || enablement.PluginID != manifest.PluginID {
		return errors.New("enablement, registration, and manifest plugin identities differ")
	}
	if enablement.ComponentKind != registration.ComponentKind || enablement.ComponentKind != manifest.ComponentKind {
		return errors.New("enablement, registration, and manifest component kinds differ")
	}
	if enablement.RegistrationPath != registration.ManifestPath || registration.ManifestPath != manifest.Path {
		return errors.New("enablement does not reference the current registered manifest path")
	}
	if enablement.RegistrationRevision != registration.Revision {
		return errors.New("enablement does not reference the current registration revision")
	}
	if !startupModePresent(manifest.StartupModes, enablement.StartupMode) {
		return fmt.Errorf("startup mode %q is not supported by the manifest", enablement.StartupMode)
	}
	if !equalPermissionSets(enablement.ApprovedPermissions, manifest.RequestedPermissions) {
		return errors.New("approved_permissions must equal the manifest's complete current request")
	}
	if !slicesEqual(enablement.ApprovedManagedAdapters, manifest.ManagedAdapters) {
		return errors.New("approved_managed_adapters must equal the manifest's complete current request")
	}
	return nil
}

// CanonicalPermissions returns a sorted copy suitable for persistence.
func CanonicalPermissions(permissions []Permission) []Permission {
	canonical := make([]Permission, len(permissions))
	copy(canonical, permissions)
	sort.Slice(canonical, func(left, right int) bool { return canonical[left] < canonical[right] })
	return canonical
}

func validateEnabledStartupMode(kind ComponentKind, mode StartupMode) error {
	switch mode {
	case StartupManual:
		return nil
	case StartupWithProject:
		if kind != ComponentService {
			return errors.New("with_project startup is supported only for services")
		}
		return nil
	default:
		return fmt.Errorf("unsupported startup mode %q", mode)
	}
}

func validateCanonicalPluginPath(path string) error {
	if path == "" || len(path) > MaxPluginPathBytes || strings.IndexByte(path, 0) >= 0 {
		return fmt.Errorf("must be a non-empty path of at most %d bytes without NUL", MaxPluginPathBytes)
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("must be canonical and absolute")
	}
	return nil
}

func strictlySortedPermissions(permissions []Permission) bool {
	for index := 1; index < len(permissions); index++ {
		if permissions[index-1] >= permissions[index] {
			return false
		}
	}
	return true
}

func permissionPresent(permissions []Permission, target Permission) bool {
	for _, permission := range permissions {
		if permission == target {
			return true
		}
	}
	return false
}

func startupModePresent(modes []StartupMode, target StartupMode) bool {
	for _, mode := range modes {
		if mode == target {
			return true
		}
	}
	return false
}

func equalPermissionSets(left, right []Permission) bool {
	left = CanonicalPermissions(left)
	right = CanonicalPermissions(right)
	return slicesEqual(left, right)
}
