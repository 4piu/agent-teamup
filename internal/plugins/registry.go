package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

const MaxRegistrations = 256

var (
	ErrRegistrationConflict = errors.New("plugin identity is selected at another path")
	ErrRegistrationNotFound = errors.New("plugin selection was not found")
	ErrPluginStillEnabled   = errors.New("plugin is still enabled by this project")
	ErrSelectionChanged     = errors.New("selected plugin manifest differs from its recorded fingerprint")
)

// ReferenceChecker tests only the selected project's enablement authority.
// Unselect and enable serialize through the toolchain update lock.
type ReferenceChecker interface {
	CheckPluginUnreferenced(context.Context, string) error
}

type ReferenceCheckerFunc func(context.Context, string) error

func (function ReferenceCheckerFunc) CheckPluginUnreferenced(ctx context.Context, pluginID string) error {
	return function(ctx, pluginID)
}

// Registration is an observation of one exact project selection. The
// manifest is reread before activation; no plugin entrypoint runs here.
type Registration struct {
	PluginID             string           `json:"plugin_id"`
	ManifestPath         string           `json:"manifest_path"`
	ManifestSHA256       string           `json:"manifest_sha256,omitempty"`
	ExecutableSHA256     string           `json:"executable_sha256,omitempty"`
	Source               string           `json:"source,omitempty"`
	ComponentKind        ComponentKind    `json:"component_kind"`
	ObservedVersion      string           `json:"observed_version"`
	Protocol             ProtocolRange    `json:"protocol"`
	StartupModes         []StartupMode    `json:"startup_modes"`
	RequestedPermissions []Permission     `json:"requested_permissions"`
	ManagedAdapters      []ManagedAdapter `json:"managed_adapters"`
	ResourceDisclosures  json.RawMessage  `json:"resource_disclosures,omitempty"`
	Revision             int64            `json:"revision"`
	RegisteredAt         time.Time        `json:"registered_at,omitempty"`
	UpdatedAt            time.Time        `json:"updated_at,omitempty"`
	unavailable          bool
}

type RegistrationResult struct {
	Registration Registration
	Changed      bool
}

// Registry is the project's toolchain selection view. It owns no separate
// registry file and never consults user-level plugin configuration.
type Registry struct {
	root       string
	references ReferenceChecker
}

func NewProjectRegistry(projectRoot string, references ReferenceChecker) (*Registry, error) {
	if references == nil {
		return nil, errors.New("project plugin reference checker is required")
	}
	if !filepath.IsAbs(projectRoot) || filepath.Clean(projectRoot) != projectRoot {
		return nil, errors.New("project root must be clean and absolute")
	}
	if _, err := toolchain.Read(projectRoot); err != nil {
		return nil, fmt.Errorf("open project plugin selections: %w", err)
	}
	return &Registry{root: projectRoot, references: references}, nil
}

func (registry *Registry) Path() string { return toolchain.Path(registry.root) }

// Register selects an explicitly supplied external manifest in this project.
// A different selected path requires replace. It does not enable or grant.
func (registry *Registry) Register(ctx context.Context, manifestPath string, replace bool) (RegistrationResult, error) {
	if err := ctx.Err(); err != nil {
		return RegistrationResult{}, err
	}
	manifest, fingerprint, err := loadManifestSnapshot(manifestPath, false)
	if err != nil {
		return RegistrationResult{}, err
	}
	var result RegistrationResult
	err = toolchain.Update(registry.root, func(document *toolchain.Document) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(document.Plugins) >= MaxRegistrations {
			if _, exists := document.Plugins[manifest.PluginID]; !exists {
				return fmt.Errorf("project plugin selections exceed %d entries", MaxRegistrations)
			}
		}
		if len(document.PluginRevisions) >= MaxRegistrations {
			if _, exists := document.PluginRevisions[manifest.PluginID]; !exists {
				return fmt.Errorf("project plugin revision history exceeds %d identities", MaxRegistrations)
			}
		}
		for id, selection := range document.Plugins {
			if id != manifest.PluginID && selection.Manifest == manifest.Path && selection.Source == "external" {
				return fmt.Errorf("manifest path is already selected as %s", id)
			}
		}
		current, exists := document.Plugins[manifest.PluginID]
		if exists && (current.Source != "external" || current.Manifest != manifest.Path) && !replace {
			return fmt.Errorf("%w: %s already has a different selected source", ErrRegistrationConflict, manifest.PluginID)
		}
		next := toolchain.Plugin{
			Source: "external", Version: manifest.PluginVersion,
			Manifest: manifest.Path, ManifestSHA256: fingerprint, Revision: 1,
		}
		if previous := document.PluginRevisions[manifest.PluginID]; previous > 0 {
			next.Revision = previous
		}
		if exists {
			if current == next {
				result = RegistrationResult{Registration: registrationFromSelection(manifest, next), Changed: false}
				return nil
			}
			if err := registry.references.CheckPluginUnreferenced(ctx, manifest.PluginID); err != nil {
				return err
			}
		}
		if exists || document.PluginRevisions[manifest.PluginID] > 0 {
			next.Revision++
		}
		document.PluginRevisions[manifest.PluginID] = next.Revision
		document.Plugins[manifest.PluginID] = next
		result = RegistrationResult{Registration: registrationFromSelection(manifest, next), Changed: true}
		return nil
	})
	return result, err
}

func (registry *Registry) List(ctx context.Context) ([]Registration, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	document, err := toolchain.Read(registry.root)
	if err != nil {
		return nil, err
	}
	if len(document.Plugins) > MaxRegistrations {
		return nil, fmt.Errorf("project plugin selections exceed %d entries", MaxRegistrations)
	}
	ids := make([]string, 0, len(document.Plugins))
	for id := range document.Plugins {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	result := make([]Registration, 0, len(ids))
	for _, id := range ids {
		result = append(result, registry.observe(id, document.Plugins[id]))
	}
	return result, nil
}

func (registry *Registry) Get(ctx context.Context, pluginID string) (Registration, error) {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return Registration{}, fmt.Errorf("plugin ID: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Registration{}, err
	}
	document, err := toolchain.Read(registry.root)
	if err != nil {
		return Registration{}, err
	}
	selection, exists := document.Plugins[pluginID]
	if !exists {
		return Registration{}, fmt.Errorf("%w: %s", ErrRegistrationNotFound, pluginID)
	}
	return registry.observe(pluginID, selection), nil
}

// WithRegistration keeps the project selection lock until the callback's
// enablement transaction finishes. A missing or drifted manifest fails closed.
func (registry *Registry) WithRegistration(ctx context.Context, pluginID string, callback func(Registration) error) error {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return fmt.Errorf("plugin ID: %w", err)
	}
	if callback == nil {
		return errors.New("plugin selection callback is required")
	}
	return toolchain.Update(registry.root, func(document *toolchain.Document) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		selection, exists := document.Plugins[pluginID]
		if !exists {
			return fmt.Errorf("%w: %s", ErrRegistrationNotFound, pluginID)
		}
		registration := registry.observe(pluginID, selection)
		if registration.unavailable {
			return fmt.Errorf("%w: %s", ErrSelectionChanged, pluginID)
		}
		return callback(cloneRegistration(registration))
	})
}

// Unregister removes this project's selection only after its enablement is
// absent or disabled. External and managed bundle files remain untouched.
func (registry *Registry) Unregister(ctx context.Context, pluginID string) (Registration, error) {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return Registration{}, fmt.Errorf("plugin ID: %w", err)
	}
	var removed Registration
	err := toolchain.Update(registry.root, func(document *toolchain.Document) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		selection, exists := document.Plugins[pluginID]
		if !exists {
			return fmt.Errorf("%w: %s", ErrRegistrationNotFound, pluginID)
		}
		if err := registry.references.CheckPluginUnreferenced(ctx, pluginID); err != nil {
			return err
		}
		removed = registry.observe(pluginID, selection)
		delete(document.Plugins, pluginID)
		document.PluginRevisions[pluginID] = selection.Revision
		return nil
	})
	return removed, err
}

func (registry *Registry) observe(pluginID string, selection toolchain.Plugin) Registration {
	path := selection.Manifest
	if selection.Source != "external" {
		path = filepath.Join(registry.root, selection.Manifest)
	}
	absent := Registration{
		PluginID: pluginID, ManifestPath: path, ManifestSHA256: selection.ManifestSHA256,
		ExecutableSHA256: selection.ExecutableSHA256,
		Source:           selection.Source, ObservedVersion: selection.Version,
		Revision: selection.Revision, unavailable: true,
	}
	manifest, err := loadSelectedManifest(absent, false)
	if err != nil || manifest.PluginID != pluginID || manifest.PluginVersion != selection.Version {
		return absent
	}
	registration := registrationFromSelection(manifest, selection)
	return registration
}

func loadManifestSnapshot(path string, evaluation bool) (Manifest, string, error) {
	canonical, data, err := readManifest(path)
	if err != nil {
		return Manifest{}, "", fmt.Errorf("%w: read selected plugin manifest: %v", ErrInvalidManifest, err)
	}
	digest := sha256.Sum256(data)
	fingerprint := hex.EncodeToString(digest[:])
	var manifest Manifest
	if evaluation {
		manifest, err = decodeManifestIgnoringProtocolCompatibility(data)
	} else {
		manifest, err = decodeManifest(data)
	}
	if err != nil {
		return Manifest{}, "", fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	manifest.Path = canonical
	manifest.Entrypoint.Executable, err = resolveExecutable(canonical, manifest.Entrypoint.Executable)
	if err != nil {
		return Manifest{}, "", fmt.Errorf("%w: entrypoint: %v", ErrInvalidManifest, err)
	}
	return manifest, fingerprint, nil
}

func loadSelectedManifest(registration Registration, evaluation bool) (Manifest, error) {
	manifest, fingerprint, err := loadManifestSnapshot(registration.ManifestPath, evaluation)
	if err != nil {
		return Manifest{}, err
	}
	if registration.ManifestSHA256 != "" && (fingerprint != registration.ManifestSHA256 || manifest.Path != registration.ManifestPath) {
		return Manifest{}, ErrSelectionChanged
	}
	if registration.Source == "local" || registration.Source == "release" {
		digest, err := toolchain.SHA256File(manifest.Entrypoint.Executable)
		if err != nil || digest != registration.ExecutableSHA256 {
			return Manifest{}, ErrSelectionChanged
		}
	}
	return manifest, nil
}

func registrationFromSelection(manifest Manifest, selection toolchain.Plugin) Registration {
	registration := registrationFromManifest(manifest, time.Time{})
	registration.Source = selection.Source
	registration.ManifestSHA256 = selection.ManifestSHA256
	registration.ExecutableSHA256 = selection.ExecutableSHA256
	registration.Revision = selection.Revision
	return registration
}

func registrationFromManifest(manifest Manifest, now time.Time) Registration {
	registration := Registration{
		PluginID: manifest.PluginID, ManifestPath: manifest.Path,
		ComponentKind: manifest.ComponentKind, ObservedVersion: manifest.PluginVersion,
		Protocol: manifest.Protocol, StartupModes: append([]StartupMode(nil), manifest.StartupModes...),
		RequestedPermissions: append([]Permission{}, manifest.RequestedPermissions...),
		ManagedAdapters:      append([]ManagedAdapter{}, manifest.ManagedAdapters...),
		ResourceDisclosures:  append(json.RawMessage(nil), manifest.ResourceDisclosures...),
		Revision:             1, RegisteredAt: now, UpdatedAt: now,
	}
	sort.Slice(registration.StartupModes, func(left, right int) bool { return registration.StartupModes[left] < registration.StartupModes[right] })
	sort.Slice(registration.RequestedPermissions, func(left, right int) bool {
		return registration.RequestedPermissions[left] < registration.RequestedPermissions[right]
	})
	return registration
}

func cloneRegistration(value Registration) Registration {
	value.StartupModes = append([]StartupMode(nil), value.StartupModes...)
	value.RequestedPermissions = append([]Permission{}, value.RequestedPermissions...)
	value.ManagedAdapters = append([]ManagedAdapter{}, value.ManagedAdapters...)
	value.ResourceDisclosures = append(json.RawMessage(nil), value.ResourceDisclosures...)
	return value
}

func slicesEqual[T comparable](left, right []T) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func validateRegistrationValue(registration Registration) error {
	if registration.unavailable {
		return ErrSelectionChanged
	}
	if err := validateIdentifier(registration.PluginID, MaxPluginIDBytes); err != nil {
		return err
	}
	if registration.Revision < 1 || !filepath.IsAbs(registration.ManifestPath) ||
		filepath.Clean(registration.ManifestPath) != registration.ManifestPath ||
		strings.IndexByte(registration.ManifestPath, 0) >= 0 {
		return errors.New("invalid plugin selection path or revision")
	}
	if err := validateLabel(registration.ObservedVersion, MaxPluginVersionBytes); err != nil {
		return err
	}
	if registration.ComponentKind != ComponentService && registration.ComponentKind != ComponentConnector && registration.ComponentKind != ComponentClient {
		return errors.New("invalid selected component kind")
	}
	if registration.Protocol.Min < 1 || registration.Protocol.Max < registration.Protocol.Min {
		return errors.New("invalid selected protocol range")
	}
	if err := validateStartupModes(registration.ComponentKind, registration.StartupModes); err != nil {
		return err
	}
	if err := validatePermissions(registration.ComponentKind, registration.RequestedPermissions); err != nil {
		return err
	}
	if err := validateManagedAdapters(registration.ComponentKind, registration.ManagedAdapters); err != nil {
		return err
	}
	return nil
}
