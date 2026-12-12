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

// Bundle defaults are non-secret JSON objects. Settings are copied once;
// template defaults are read from the selected bundle.
const (
	defaultsDirectory = "config-defaults"
	defaultsFile      = "settings.json"
	templatesFile     = "templates.json"
)

// pluginConfigPath is the plugin's settings file in the room's configuration
// folder, `.teamup/config/plugin.<short>.json`.
func pluginConfigPath(projectRoot, pluginID string) string {
	return filepath.Join(projectRoot, ".teamup", "config", configprovider.PluginFile(pluginID))
}

// validateConfigDefaults vets a source bundle before it is published.
func validateConfigDefaults(source string, templatesSchema []byte) error {
	info, err := os.Lstat(source)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("plugin config defaults: %w", err)
	}
	onlyDefaults := errors.New("plugin config defaults hold only settings.json and templates.json, regular files")
	if !info.IsDir() {
		return onlyDefaults
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		return fmt.Errorf("plugin config defaults: %w", err)
	}
	if len(entries) == 0 {
		return onlyDefaults
	}
	for _, entry := range entries {
		name := entry.Name()
		if name != defaultsFile && (name != templatesFile || templatesSchema == nil) {
			return onlyDefaults
		}
		path := filepath.Join(source, name)
		// A source folder may link a default file. Check the opened target.
		file, info, err := openRegularFile(path)
		if err != nil {
			return onlyDefaults
		}
		executable := configExecutable(path, info)
		data, err := io.ReadAll(io.LimitReader(file, configprovider.MaxJSONSectionBytes+1))
		closeErr := file.Close()
		if executable {
			return fmt.Errorf("plugin config default must be nonexecutable: %s", name)
		}
		if err := errors.Join(err, closeErr); err != nil {
			return err
		}
		if name == templatesFile {
			err = configprovider.CheckPluginFileAgainst(templatesSchema, data)
		} else {
			err = configprovider.CheckPluginFile(data)
		}
		if err != nil {
			return fmt.Errorf("plugin config defaults: %s %w", name, err)
		}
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
	data, err := readSourceMember(filepath.Join(source, defaultsFile), configprovider.MaxJSONSectionBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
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
