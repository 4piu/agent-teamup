package plugininstall

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"syscall"

	"github.com/4piu/agent-teamup/internal/plugins"
)

// ContentError identifies an unusable source bundle, before publication writes
// project state. Storage errors from publication retain their own identity.
type ContentError struct{ Cause error }

func (e *ContentError) Error() string { return e.Cause.Error() }
func (e *ContentError) Unwrap() error { return e.Cause }

// CheckBundle checks every content requirement shared by staging and publication.
// It reads the unpacked bundle without creating project state.
func CheckBundle(ctx context.Context, source string) (plugins.Manifest, error) {
	manifest, err := checkBundle(ctx, source)
	var errno syscall.Errno
	// Missing or structurally invalid members are content verdicts. Resource,
	// device and access failures belong to the storage layer.
	storageFailure := errors.As(err, &errno) && errno != syscall.ENOENT && errno != syscall.ENOTDIR && errno != syscall.ELOOP
	if err != nil && ctx.Err() == nil && !storageFailure {
		err = &ContentError{Cause: err}
	}
	return manifest, err
}

func checkBundle(ctx context.Context, source string) (plugins.Manifest, error) {
	var empty plugins.Manifest
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if err := checkDirectory(source); err != nil {
		return empty, fmt.Errorf("bundle: %w", err)
	}
	manifest, err := plugins.LoadManifest(filepath.Join(source, "manifest.json"))
	if err != nil {
		return empty, fmt.Errorf("manifest.json: %w", err)
	}
	if !safePathPart(manifest.PluginVersion) {
		return empty, fmt.Errorf("plugin version is unsafe as a managed path component")
	}
	executableRel, err := filepath.Rel(source, manifest.Entrypoint.Executable)
	if err != nil || !safeRelative(executableRel) || executableRel == "manifest.json" {
		return empty, fmt.Errorf("plugin executable must be inside the local bundle")
	}
	if err := validateBundleSource(ctx, source, executableRel); err != nil {
		return empty, err
	}
	for _, name := range []string{"manifest.json", executableRel, "THIRD_PARTY_NOTICES.txt"} {
		if err := checkRegular(filepath.Join(source, name)); err != nil {
			return empty, fmt.Errorf("required bundle member %q: %w", name, err)
		}
	}
	return manifest, nil
}
