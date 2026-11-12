package plugininstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"syscall"

	"github.com/4piu/agent-teamup/internal/configprovider"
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
	if err := checkDeclaredSchemas(source, manifest); err != nil {
		return empty, err
	}
	for _, name := range []string{"manifest.json", executableRel, "THIRD_PARTY_NOTICES.txt"} {
		if err := checkRegular(filepath.Join(source, name)); err != nil {
			return empty, fmt.Errorf("required bundle member %q: %w", name, err)
		}
	}
	return manifest, nil
}

// checkDeclaredSchemas applies SC-1 and SC-2: every declared settings schema
// is a present, usable bundle file, and the bundle's default settings pass the
// schema declared for the plugin's own file.
func checkDeclaredSchemas(source string, manifest plugins.Manifest) error {
	keys := make([]string, 0, len(manifest.ConfigSchemas))
	for key := range manifest.ConfigSchemas {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	schemas := map[string][]byte{}
	for _, key := range keys {
		rel := manifest.ConfigSchemas[key]
		path := filepath.Join(source, rel)
		if err := checkRegular(path); err != nil {
			return fmt.Errorf("config_schemas %s: %s: %w", key, rel, err)
		}
		if info, err := os.Lstat(path); err == nil && info.Size() > configprovider.MaxJSONSectionBytes {
			return fmt.Errorf("config_schemas %s: %s is larger than the limit of at most %d bytes", key, rel, configprovider.MaxJSONSectionBytes)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("config_schemas %s: %s: %w", key, rel, err)
		}
		if err := configprovider.CheckHostSchema(data); err != nil {
			return fmt.Errorf("config_schemas %s: %s: %w", key, rel, err)
		}
		schemas[key] = data
	}
	schema, declared := schemas["plugins/"+manifest.PluginID+".json"]
	if !declared {
		return nil
	}
	defaults, err := os.ReadFile(filepath.Join(source, defaultsDirectory, defaultsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s/%s: %w", defaultsDirectory, defaultsFile, err)
	}
	if err := configprovider.CheckPluginFileAgainst(schema, defaults); err != nil {
		return fmt.Errorf("%s/%s: %w", defaultsDirectory, defaultsFile, err)
	}
	return nil
}
