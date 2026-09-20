package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

const (
	RegistryFormatVersion = 1
	MaxRegistryBytes      = 256 << 10
	MaxRegistrations      = 256
)

var (
	ErrRegistrationConflict = errors.New("plugin identity is registered at another path")
	ErrRegistrationNotFound = errors.New("plugin registration was not found")
	ErrPluginStillEnabled   = errors.New("plugin is still enabled by a project")
)

// ReferenceChecker proves that removing a user registration cannot leave a
// dangling project enablement. Enablement creation must serialize through the
// same registry lock before R6 checkpoint 2 exposes it.
type ReferenceChecker interface {
	CheckPluginUnreferenced(context.Context, string) error
}

type ReferenceCheckerFunc func(context.Context, string) error

func (function ReferenceCheckerFunc) CheckPluginUnreferenced(ctx context.Context, pluginID string) error {
	return function(ctx, pluginID)
}

// Registration is the bounded observation recorded when the user explicitly
// trusts one manifest path. Activation always rereads ManifestPath.
type Registration struct {
	PluginID             string          `json:"plugin_id"`
	ManifestPath         string          `json:"manifest_path"`
	ComponentKind        ComponentKind   `json:"component_kind"`
	ObservedVersion      string          `json:"observed_version"`
	Protocol             ProtocolRange   `json:"protocol"`
	StartupModes         []StartupMode   `json:"startup_modes"`
	RequestedPermissions []Permission    `json:"requested_permissions"`
	ResourceDisclosures  json.RawMessage `json:"resource_disclosures,omitempty"`
	Revision             int64           `json:"revision"`
	RegisteredAt         time.Time       `json:"registered_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
}

// RegistrationResult reports an explicit registry mutation.
type RegistrationResult struct {
	Registration Registration
	Changed      bool
}

// Registry serializes one user-level registration file with a private lock.
type Registry struct {
	directory  string
	path       string
	lockPath   string
	now        func() time.Time
	references ReferenceChecker
}

type registryDocument struct {
	FormatVersion int            `json:"format_version"`
	Registrations []Registration `json:"registrations"`
}

// OpenUserRegistry resolves the rootless XDG registration location.
func OpenUserRegistry() (*Registry, error) {
	directory, err := localruntime.ResolveUserConfigDir()
	if err != nil {
		return nil, err
	}
	dataDirectory, err := localruntime.ResolveUserDataDir()
	if err != nil {
		return nil, err
	}
	return NewRegistry(directory, projectSQLiteReferenceChecker{projectsDirectory: filepath.Join(dataDirectory, "projects")})
}

// NewRegistry constructs a registry rooted in an existing private directory.
// The explicit constructor keeps tests isolated without changing process-wide
// XDG variables.
func NewRegistry(directory string, references ReferenceChecker) (*Registry, error) {
	if !filepath.IsAbs(directory) {
		return nil, errors.New("plugin registry directory must be absolute")
	}
	if references == nil {
		return nil, errors.New("plugin registry reference checker is required")
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return nil, fmt.Errorf("inspect plugin registry directory: %w", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm() != 0o700 {
		return nil, errors.New("plugin registry directory must be a private same-user directory")
	}
	return &Registry{
		directory:  directory,
		path:       filepath.Join(directory, "plugins.json"),
		lockPath:   filepath.Join(directory, "plugins.lock"),
		now:        time.Now,
		references: references,
	}, nil
}

func (registry *Registry) Path() string { return registry.path }

// Register validates but never executes the manifest entrypoint.
func (registry *Registry) Register(ctx context.Context, manifestPath string, replace bool) (RegistrationResult, error) {
	manifest, err := LoadManifest(manifestPath)
	if err != nil {
		return RegistrationResult{}, err
	}
	lock, err := registry.acquire(ctx)
	if err != nil {
		return RegistrationResult{}, err
	}
	defer lock.release()
	document, err := registry.read()
	if err != nil {
		return RegistrationResult{}, err
	}
	index := sort.Search(len(document.Registrations), func(index int) bool {
		return document.Registrations[index].PluginID >= manifest.PluginID
	})
	now := registry.now().UTC()
	registration := registrationFromManifest(manifest, now)
	changed := true
	if index < len(document.Registrations) && document.Registrations[index].PluginID == manifest.PluginID {
		current := document.Registrations[index]
		if current.ManifestPath != manifest.Path && !replace {
			return RegistrationResult{}, fmt.Errorf("%w: %s already has a different registered path", ErrRegistrationConflict, manifest.PluginID)
		}
		registration.RegisteredAt = current.RegisteredAt
		registration.Revision = current.Revision
		if equalRegistrationObservation(current, registration) {
			return RegistrationResult{Registration: cloneRegistration(current)}, nil
		}
		registration.Revision++
		registration.UpdatedAt = now
		document.Registrations[index] = registration
	} else {
		if len(document.Registrations) >= MaxRegistrations {
			return RegistrationResult{}, fmt.Errorf("plugin registry exceeds %d entries", MaxRegistrations)
		}
		for _, current := range document.Registrations {
			if current.ManifestPath == manifest.Path {
				return RegistrationResult{}, fmt.Errorf("manifest path is already registered as %s", current.PluginID)
			}
		}
		document.Registrations = append(document.Registrations, Registration{})
		copy(document.Registrations[index+1:], document.Registrations[index:])
		document.Registrations[index] = registration
	}
	if err := registry.write(document); err != nil {
		return RegistrationResult{}, err
	}
	return RegistrationResult{Registration: cloneRegistration(registration), Changed: changed}, nil
}

// List returns registrations ordered by plugin identity.
func (registry *Registry) List(ctx context.Context) ([]Registration, error) {
	lock, err := registry.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer lock.release()
	document, err := registry.read()
	if err != nil {
		return nil, err
	}
	result := make([]Registration, len(document.Registrations))
	for index, registration := range document.Registrations {
		result[index] = cloneRegistration(registration)
	}
	return result, nil
}

// Get returns one current registration without activating it.
func (registry *Registry) Get(ctx context.Context, pluginID string) (Registration, error) {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return Registration{}, fmt.Errorf("plugin ID: %w", err)
	}
	registrations, err := registry.List(ctx)
	if err != nil {
		return Registration{}, err
	}
	index := sort.Search(len(registrations), func(index int) bool { return registrations[index].PluginID >= pluginID })
	if index == len(registrations) || registrations[index].PluginID != pluginID {
		return Registration{}, fmt.Errorf("%w: %s", ErrRegistrationNotFound, pluginID)
	}
	return registrations[index], nil
}

// WithRegistration holds the user-registry lock while callback observes one
// registration. Project enablement creation uses this boundary so unregister
// cannot prove the identity unreferenced until the project config commit is
// durable. Callback must not call another Registry method.
func (registry *Registry) WithRegistration(ctx context.Context, pluginID string, callback func(Registration) error) error {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return fmt.Errorf("plugin ID: %w", err)
	}
	if callback == nil {
		return errors.New("plugin registration callback is required")
	}
	lock, err := registry.acquire(ctx)
	if err != nil {
		return err
	}
	defer lock.release()
	document, err := registry.read()
	if err != nil {
		return err
	}
	index := sort.Search(len(document.Registrations), func(index int) bool {
		return document.Registrations[index].PluginID >= pluginID
	})
	if index == len(document.Registrations) || document.Registrations[index].PluginID != pluginID {
		return fmt.Errorf("%w: %s", ErrRegistrationNotFound, pluginID)
	}
	return callback(cloneRegistration(document.Registrations[index]))
}

// Unregister removes only Teamup's path record. The caller must first prove
// that no project still enables the plugin; this package never deletes plugin
// files.
func (registry *Registry) Unregister(ctx context.Context, pluginID string) (Registration, error) {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return Registration{}, fmt.Errorf("plugin ID: %w", err)
	}
	lock, err := registry.acquire(ctx)
	if err != nil {
		return Registration{}, err
	}
	defer lock.release()
	document, err := registry.read()
	if err != nil {
		return Registration{}, err
	}
	index := sort.Search(len(document.Registrations), func(index int) bool {
		return document.Registrations[index].PluginID >= pluginID
	})
	if index == len(document.Registrations) || document.Registrations[index].PluginID != pluginID {
		return Registration{}, fmt.Errorf("%w: %s", ErrRegistrationNotFound, pluginID)
	}
	if err := registry.references.CheckPluginUnreferenced(ctx, pluginID); err != nil {
		return Registration{}, err
	}
	removed := cloneRegistration(document.Registrations[index])
	document.Registrations = append(document.Registrations[:index], document.Registrations[index+1:]...)
	if err := registry.write(document); err != nil {
		return Registration{}, err
	}
	return removed, nil
}

func registrationFromManifest(manifest Manifest, now time.Time) Registration {
	registration := Registration{
		PluginID: manifest.PluginID, ManifestPath: manifest.Path,
		ComponentKind: manifest.ComponentKind, ObservedVersion: manifest.PluginVersion,
		Protocol: manifest.Protocol, StartupModes: append([]StartupMode(nil), manifest.StartupModes...),
		RequestedPermissions: append([]Permission{}, manifest.RequestedPermissions...),
		ResourceDisclosures:  append(json.RawMessage(nil), manifest.ResourceDisclosures...),
		Revision:             1, RegisteredAt: now, UpdatedAt: now,
	}
	sort.Slice(registration.StartupModes, func(left, right int) bool {
		return registration.StartupModes[left] < registration.StartupModes[right]
	})
	sort.Slice(registration.RequestedPermissions, func(left, right int) bool {
		return registration.RequestedPermissions[left] < registration.RequestedPermissions[right]
	})
	return registration
}

func equalRegistrationObservation(left, right Registration) bool {
	left.Revision, right.Revision = 0, 0
	left.RegisteredAt, right.RegisteredAt = time.Time{}, time.Time{}
	left.UpdatedAt, right.UpdatedAt = time.Time{}, time.Time{}
	return left.PluginID == right.PluginID && left.ManifestPath == right.ManifestPath &&
		left.ComponentKind == right.ComponentKind && left.ObservedVersion == right.ObservedVersion &&
		left.Protocol == right.Protocol && slicesEqual(left.StartupModes, right.StartupModes) &&
		slicesEqual(left.RequestedPermissions, right.RequestedPermissions) &&
		bytes.Equal(left.ResourceDisclosures, right.ResourceDisclosures)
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

func cloneRegistration(value Registration) Registration {
	value.StartupModes = append([]StartupMode(nil), value.StartupModes...)
	value.RequestedPermissions = append([]Permission{}, value.RequestedPermissions...)
	value.ResourceDisclosures = append(json.RawMessage(nil), value.ResourceDisclosures...)
	return value
}

func (registry *Registry) read() (registryDocument, error) {
	document := registryDocument{FormatVersion: RegistryFormatVersion, Registrations: []Registration{}}
	fd, err := syscall.Open(registry.path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ENOENT) {
		return document, nil
	}
	if err != nil {
		return registryDocument{}, fmt.Errorf("open plugin registry: %w", err)
	}
	file := os.NewFile(uintptr(fd), registry.path)
	defer file.Close()
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return registryDocument{}, fmt.Errorf("inspect plugin registry: %w", err)
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG || stat.Uid != uint32(os.Geteuid()) || stat.Mode&0o077 != 0 || stat.Size > MaxRegistryBytes {
		return registryDocument{}, errors.New("unsafe plugin registry metadata")
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxRegistryBytes+1))
	if err != nil || len(data) > MaxRegistryBytes {
		return registryDocument{}, errors.New("invalid plugin registry size")
	}
	if err := rejectDuplicateNames(data); err != nil {
		return registryDocument{}, fmt.Errorf("decode plugin registry: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return registryDocument{}, fmt.Errorf("decode plugin registry: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return registryDocument{}, errors.New("plugin registry contains trailing JSON")
	}
	if err := validateRegistryDocument(document); err != nil {
		return registryDocument{}, err
	}
	return document, nil
}

func validateRegistryDocument(document registryDocument) error {
	if document.FormatVersion != RegistryFormatVersion || document.Registrations == nil {
		return errors.New("invalid plugin registry version or fields")
	}
	if len(document.Registrations) > MaxRegistrations {
		return fmt.Errorf("plugin registry exceeds %d entries", MaxRegistrations)
	}
	previous := ""
	paths := make(map[string]struct{}, len(document.Registrations))
	for index, registration := range document.Registrations {
		if err := validateIdentifier(registration.PluginID, MaxPluginIDBytes); err != nil {
			return fmt.Errorf("registration %d plugin_id: %w", index, err)
		}
		if index > 0 && registration.PluginID <= previous {
			return errors.New("plugin registrations must be uniquely sorted by plugin_id")
		}
		previous = registration.PluginID
		if !filepath.IsAbs(registration.ManifestPath) || strings.IndexByte(registration.ManifestPath, 0) >= 0 || filepath.Clean(registration.ManifestPath) != registration.ManifestPath {
			return fmt.Errorf("registration %s has non-canonical manifest path", registration.PluginID)
		}
		if _, exists := paths[registration.ManifestPath]; exists {
			return errors.New("plugin registry contains a duplicate manifest path")
		}
		paths[registration.ManifestPath] = struct{}{}
		if registration.ComponentKind != ComponentService && registration.ComponentKind != ComponentConnector && registration.ComponentKind != ComponentClient {
			return fmt.Errorf("registration %s has invalid component kind", registration.PluginID)
		}
		if err := validateLabel(registration.ObservedVersion, MaxPluginVersionBytes); err != nil {
			return fmt.Errorf("registration %s observed_version: %w", registration.PluginID, err)
		}
		if registration.Protocol.Min < 1 || registration.Protocol.Max < registration.Protocol.Min {
			return fmt.Errorf("registration %s has invalid protocol range", registration.PluginID)
		}
		if err := validateStartupModes(registration.ComponentKind, registration.StartupModes); err != nil {
			return fmt.Errorf("registration %s: %w", registration.PluginID, err)
		}
		if err := validatePermissions(registration.ComponentKind, registration.RequestedPermissions); err != nil {
			return fmt.Errorf("registration %s: %w", registration.PluginID, err)
		}
		if registration.ComponentKind == ComponentService {
			publish := false
			for _, permission := range registration.RequestedPermissions {
				publish = publish || permission == PermissionServicePublish
			}
			if !publish {
				return fmt.Errorf("registration %s service lacks service.publish", registration.PluginID)
			}
		}
		if registration.ResourceDisclosures != nil {
			canonical, err := canonicalJSONObject(registration.ResourceDisclosures, MaxManifestBytes)
			if err != nil || !bytes.Equal(canonical, registration.ResourceDisclosures) {
				return fmt.Errorf("registration %s has invalid resource disclosures", registration.PluginID)
			}
		}
		if registration.Revision < 1 || registration.RegisteredAt.IsZero() || registration.UpdatedAt.Before(registration.RegisteredAt) {
			return fmt.Errorf("registration %s has invalid revision or timestamps", registration.PluginID)
		}
	}
	return nil
}

func (registry *Registry) write(document registryDocument) error {
	if err := validateRegistryDocument(document); err != nil {
		return err
	}
	data, err := json.Marshal(document)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > MaxRegistryBytes {
		return fmt.Errorf("plugin registry exceeds %d bytes", MaxRegistryBytes)
	}
	temporary, err := os.CreateTemp(registry.directory, ".plugins.json.tmp-")
	if err != nil {
		return fmt.Errorf("create plugin registry temporary file: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, registry.path); err != nil {
		return err
	}
	directory, err := os.Open(registry.directory)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

type registryLock struct{ file *os.File }

func (registry *Registry) acquire(ctx context.Context) (*registryLock, error) {
	fd, err := syscall.Open(registry.lockPath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open plugin registry lock: %w", err)
	}
	file := os.NewFile(uintptr(fd), registry.lockPath)
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		file.Close()
		return nil, err
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG || stat.Uid != uint32(os.Geteuid()) || stat.Mode&0o077 != 0 {
		file.Close()
		return nil, errors.New("unsafe plugin registry lock metadata")
	}
	for {
		err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return &registryLock{file: file}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			file.Close()
			return nil, fmt.Errorf("lock plugin registry: %w", err)
		}
		select {
		case <-ctx.Done():
			file.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (lock *registryLock) release() {
	if lock == nil || lock.file == nil {
		return
	}
	_ = syscall.Flock(int(lock.file.Fd()), syscall.LOCK_UN)
	_ = lock.file.Close()
}
