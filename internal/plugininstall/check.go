package plugininstall

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"syscall"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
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
	if err := project.CheckDirectory(source); err != nil {
		return empty, fmt.Errorf("bundle: %w", err)
	}
	manifest, err := plugins.LoadBundleManifest(source)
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
	// The schema check runs first so a declared schema that is a link or otherwise
	// unusable is reported with its config_schemas context.
	schemas, err := checkDeclaredSchemas(source, manifest)
	if err != nil {
		return empty, err
	}
	if err := validateConfigDefaults(filepath.Join(source, defaultsDirectory), schemas[templatesFile]); err != nil {
		return empty, err
	}
	if err := validateBundleSource(ctx, source); err != nil {
		return empty, err
	}
	if err := checkDefaultsAgainstSchema(source, manifest, schemas); err != nil {
		return empty, err
	}
	for _, name := range []string{"manifest.json", executableRel, "THIRD_PARTY_NOTICES.txt"} {
		if err := checkSourceRegular(filepath.Join(source, name)); err != nil {
			return empty, fmt.Errorf("required bundle member %q: %w", name, err)
		}
	}
	return manifest, nil
}

// checkDeclaredSchemas checks that every declared settings schema is a
// present, usable bundle file. It returns the schemas by config file key.
func checkDeclaredSchemas(source string, manifest plugins.Manifest) (map[string][]byte, error) {
	keys := make([]string, 0, len(manifest.ConfigSchemas))
	for key := range manifest.ConfigSchemas {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	schemas := map[string][]byte{}
	for _, key := range keys {
		rel := manifest.ConfigSchemas[key]
		path := filepath.Join(source, rel)
		data, err := readSourceMember(path, configprovider.MaxJSONSectionBytes)
		if err != nil {
			return nil, fmt.Errorf("config_schemas %s: %s: %w", key, rel, err)
		}
		if err := configprovider.CheckHostSchema(data); err != nil {
			return nil, fmt.Errorf("config_schemas %s: %s: %w", key, rel, err)
		}
		schemas[key] = data
	}
	return schemas, nil
}

// checkDefaultsAgainstSchema checks defaults after the member rules have vetted
// the defaults file: the defaults pass the schema declared for the plugin's
// own settings file.
func checkDefaultsAgainstSchema(source string, manifest plugins.Manifest, schemas map[string][]byte) error {
	schema, declared := schemas[configprovider.PluginFile(manifest.PluginID)]
	if !declared {
		return nil
	}
	defaults, err := readSourceMember(filepath.Join(source, defaultsDirectory, defaultsFile), configprovider.MaxJSONSectionBytes)
	haveDefaults := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s/%s: %w", defaultsDirectory, defaultsFile, err)
	}
	if haveDefaults {
		if err := configprovider.CheckPluginFileAgainst(schema, defaults); err != nil {
			return fmt.Errorf("%s/%s: %w", defaultsDirectory, defaultsFile, err)
		}
	}
	if err := configprovider.CheckPluginAnnotations(schema, defaults); err != nil {
		return fmt.Errorf("config_schemas %s: %w", configprovider.PluginFile(manifest.PluginID), err)
	}
	return nil
}

func checkBundleRegular(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

func checkDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a folder", path)
	}
	return nil
}

func checkRegular(path string) error { return checkBundleRegular(path) }

// checkSourceRegular accepts a regular file in a plugin folder the person
// chose, or a link they made that leads to one.
func checkSourceRegular(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

// readSourceMember reads a member of a plugin folder the person chose, without
// waiting on a pipe and never past limit bytes; the type and size are judged
// on the handle that is read.
func readSourceMember(path string, limit int64) ([]byte, error) {
	file, info, err := openRegularFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	defer file.Close()
	if info.Size() > limit {
		return nil, fmt.Errorf("%s is larger than the limit of at most %d bytes", path, limit)
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than the limit of at most %d bytes", path, limit)
	}
	return data, nil
}
