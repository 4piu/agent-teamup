package plugininstall

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// InspectOwnedConfig inventories exact packaged candidates and mutable active
// config for plugin IDs selected or recorded in the project bundle ledger.
// Missing recorded paths are tolerated for an interrupted destroy; unknown
// paths and symlinks are not.
func InspectOwnedConfig(projectRoot string) (OwnedInventory, error) {
	if !filepath.IsAbs(projectRoot) || filepath.Clean(projectRoot) != projectRoot {
		return OwnedInventory{}, errors.New("project root must be clean and absolute")
	}
	state := filepath.Join(projectRoot, ".teamup")
	if err := project.CheckDirectory(state); err != nil {
		return OwnedInventory{}, err
	}
	ledger, _, err := readLedger(projectRoot)
	if err != nil {
		return OwnedInventory{}, err
	}
	selected, err := toolchain.Read(projectRoot)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return OwnedInventory{}, err
	}
	root := filepath.Join(state, "plugin-config")
	allowedDirs := map[string]bool{root: true}
	activeDirs := map[string]bool{}
	knownIDs := map[string]bool{}
	for id := range selected.Plugins {
		knownIDs[id] = true
		activeDirs[filepath.Join(root, id, "active")] = true
	}
	for _, receipt := range ledger.Bundles {
		knownIDs[receipt.PluginID] = true
	}
	for id := range knownIDs {
		if err := plugins.ValidatePluginID(id); err != nil {
			return OwnedInventory{}, err
		}
		idDir := filepath.Join(root, id)
		active := filepath.Join(idDir, "active")
		allowedDirs[idDir] = true
		if activeDirs[active] {
			allowedDirs[active] = true
		}
	}
	result := OwnedInventory{Files: map[string]string{}}
	for dir := range allowedDirs {
		if dir != root {
			result.Directories = append(result.Directories, dir)
		}
	}
	sort.Strings(result.Directories)
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return result, nil
	} else if err != nil {
		return OwnedInventory{}, err
	}
	files, dirs, total := 0, 0, int64(0)
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			dirs++
			if dirs > maxBundleFiles*plugins.MaxRegistrations || strings.Count(strings.TrimPrefix(path, root), string(filepath.Separator)) > 18 {
				return errors.New("plugin config inventory exceeds directory or depth limit")
			}
			if path != root && !allowedDirs[path] && !withinActiveTree(path, activeDirs) {
				return fmt.Errorf("%s is a plugin settings folder Teamup didn't create; move it aside and try again", path)
			}
			if err := checkConfigDirectory(path); err != nil {
				return err
			}
			if !allowedDirs[path] {
				result.Directories = append(result.Directories, path)
			}
			return nil
		}
		if err := checkRegular(path); err != nil {
			return fmt.Errorf("%s isn't a regular file; move it aside and try again", path)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files++
		total += info.Size()
		if files > maxBundleFiles*plugins.MaxRegistrations || total > maxBundleBytes*plugins.MaxRegistrations {
			return errors.New("plugin config inventory exceeds size or file limit")
		}
		if !withinActiveTree(path, activeDirs) {
			return fmt.Errorf("%s is a plugin settings file Teamup didn't create; move it aside and try again", path)
		}
		result.Files[path] = ""
		return nil
	})
	if err != nil {
		return OwnedInventory{}, err
	}
	sort.Strings(result.Directories)
	return result, nil
}

// checkConfigDirectory requires a real directory, not a link.
func checkConfigDirectory(path string) error { return checkDirectory(path) }

func withinActiveTree(path string, activeDirs map[string]bool) bool {
	for active := range activeDirs {
		if strings.HasPrefix(path, active+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
