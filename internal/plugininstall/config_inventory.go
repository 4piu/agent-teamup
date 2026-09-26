package plugininstall

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/4piu/agent-teamup/internal/plugins"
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
	if err := checkDirectory(state); err != nil {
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
	defaultsFiles := map[string]string{}
	knownIDs := map[string]bool{}
	for id := range selected.Plugins {
		knownIDs[id] = true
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
		allowedDirs[filepath.Join(idDir, "defaults")] = true
		allowedDirs[active] = true
		activeDirs[active] = true
	}
	for _, receipt := range ledger.Bundles {
		defaultsRel := "config-defaults"
		found := false
		for _, rel := range receipt.Directories {
			if rel == defaultsRel {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		candidate := filepath.Join(root, receipt.PluginID, "defaults", receipt.Version+"-"+receipt.Digest)
		allowedDirs[candidate] = true
		for _, rel := range receipt.Directories {
			if strings.HasPrefix(rel, defaultsRel+string(filepath.Separator)) {
				child := strings.TrimPrefix(rel, defaultsRel+string(filepath.Separator))
				allowedDirs[filepath.Join(candidate, child)] = true
			}
		}
		for rel, file := range receipt.Files {
			if strings.HasPrefix(rel, defaultsRel+string(filepath.Separator)) {
				child := strings.TrimPrefix(rel, defaultsRel+string(filepath.Separator))
				defaultsFiles[filepath.Join(candidate, child)] = file.SHA256
			}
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
				return fmt.Errorf("unrecorded plugin config directory %s", path)
			}
			if err := checkPrivateConfigDirectory(path); err != nil {
				return err
			}
			if !allowedDirs[path] {
				result.Directories = append(result.Directories, path)
			}
			return nil
		}
		if err := checkRegular(path); err != nil {
			return fmt.Errorf("unsafe plugin config file %s: %w", path, err)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Nlink != 1 {
			return fmt.Errorf("plugin config file has multiple links: %s", path)
		}
		files++
		total += info.Size()
		if files > maxBundleFiles*plugins.MaxRegistrations || total > maxBundleBytes*plugins.MaxRegistrations {
			return errors.New("plugin config inventory exceeds size or file limit")
		}
		hash, err := toolchain.SHA256File(path)
		if err != nil {
			return err
		}
		if expected, ok := defaultsFiles[path]; ok {
			if info.Mode().Perm() != 0o400 || hash != expected {
				return fmt.Errorf("plugin config default differs from installed bundle: %s", path)
			}
		} else if withinActiveTree(path, activeDirs) {
			if info.Mode().Perm()&0o077 != 0 {
				return fmt.Errorf("plugin active config is not private: %s", path)
			}
		} else {
			return fmt.Errorf("unrecorded plugin config file %s", path)
		}
		result.Files[path] = hash
		return nil
	})
	if err != nil {
		return OwnedInventory{}, err
	}
	sort.Strings(result.Directories)
	return result, nil
}

func withinActiveTree(path string, activeDirs map[string]bool) bool {
	for active := range activeDirs {
		if strings.HasPrefix(path, active+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
