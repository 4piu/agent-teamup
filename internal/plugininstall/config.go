package plugininstall

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// defaultsDirectory and defaultsFile name a bundle's non-secret default
// settings: one JSON object, which becomes the plugin's file in the room's
// configuration folder.
const (
	defaultsDirectory = "config-defaults"
	defaultsFile      = "settings.json"
)

// pluginConfigPath is the plugin's settings file in the room's configuration
// folder, `.teamup/config/plugin.<short>.json`.
func pluginConfigPath(projectRoot, pluginID string) string {
	return filepath.Join(projectRoot, ".teamup", "config", configprovider.PluginFile(pluginID))
}

// validateConfigDefaults checks a bundle's default settings without creating
// anything: only settings.json, nonexecutable, holding a JSON object the room
// can load.
func validateConfigDefaults(source string, followLinks bool) error {
	entries, err := os.ReadDir(source)
	if err != nil {
		return fmt.Errorf("plugin config defaults: %w", err)
	}
	if len(entries) != 1 || entries[0].Name() != defaultsFile ||
		!(entries[0].Type().IsRegular() || followLinks && entries[0].Type()&os.ModeSymlink != 0) {
		return fmt.Errorf("plugin config defaults hold only %s, a regular file", defaultsFile)
	}
	path := filepath.Join(source, defaultsFile)
	// A plugin folder the person chose may link the file; it is judged as
	// the regular file it leads to, read through one handle.
	file, info, err := openRegularFile(path)
	if err != nil {
		return fmt.Errorf("plugin config defaults hold only %s, a regular file", defaultsFile)
	}
	defer file.Close()
	if !info.Mode().IsRegular() {
		return fmt.Errorf("plugin config defaults hold only %s, a regular file", defaultsFile)
	}
	if configExecutable(path, info) {
		return fmt.Errorf("plugin config default must be nonexecutable: %s", defaultsFile)
	}
	if info.Size() > configprovider.MaxJSONSectionBytes {
		return fmt.Errorf("plugin config defaults are larger than the limit of at most %d bytes", configprovider.MaxJSONSectionBytes)
	}
	data, err := io.ReadAll(io.LimitReader(file, configprovider.MaxJSONSectionBytes+1))
	if err != nil {
		return err
	}
	if err := configprovider.CheckPluginFile(data); err != nil {
		return fmt.Errorf("plugin config defaults: %s %w", defaultsFile, err)
	}
	return nil
}

// installConfigDefaults writes the bundle's default settings as the plugin's
// file in the configuration folder, once. A file already there is the user's
// and is never overwritten, merged or migrated. The write is a temporary file,
// synced and renamed without replacing, so a crash leaves the old state or the
// new file; the temporary name belongs to the installer and is reused.
func installConfigDefaults(ctx context.Context, projectRoot, bundle string, receipt bundleReceipt) error {
	source := filepath.Join(bundle, defaultsDirectory)
	if _, err := os.Lstat(source); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := project.CheckDirectory(source); err != nil {
		return fmt.Errorf("plugin config defaults: %w", err)
	}
	if err := validateConfigDefaults(source, false); err != nil {
		return err
	}
	target := pluginConfigPath(projectRoot, receipt.PluginID)
	temporary := filepath.Join(filepath.Dir(target), "."+receipt.PluginID+".json.installing")
	if _, err := os.Lstat(target); err == nil {
		// An interrupted install may have left its own temporary name behind.
		if err := os.Remove(temporary); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(source, defaultsFile))
	if err != nil {
		return err
	}
	directory := filepath.Dir(target)
	for _, dir := range []string{filepath.Dir(directory), directory} {
		if err := ensurePrivateDirectory(dir); err != nil {
			return err
		}
	}
	if err := os.Remove(temporary); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := project.CreatePrivateFile(temporary)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	if err := os.Link(temporary, target); err != nil && !errors.Is(err, os.ErrExist) {
		_ = os.Remove(temporary)
		return err
	}
	if err := os.Remove(temporary); err != nil {
		return err
	}
	return syncDirectory(directory)
}

// SettingsFileCollisionError means selection would make two plugins share a settings file.
type SettingsFileCollisionError struct {
	first, second, file string
}

func (err *SettingsFileCollisionError) Error() string {
	return fmt.Sprintf("install: %s and %s would share the settings file %s.", err.first, err.second, err.file)
}

// CheckSettingsFileNames refuses selections that would share one settings file.
func CheckSettingsFileNames(selected map[string]toolchain.Plugin, incoming ...string) error {
	ids := make([]string, 0, len(selected)+len(incoming))
	for id := range selected {
		ids = append(ids, id)
	}
	ids = append(ids, incoming...)
	sort.Strings(ids)
	owners := make(map[string]string, len(ids))
	for _, id := range ids {
		file := configprovider.PluginFile(id)
		if owner := owners[file]; owner != "" && owner != id {
			return &SettingsFileCollisionError{first: owner, second: id, file: file}
		}
		owners[file] = id
	}
	return nil
}
