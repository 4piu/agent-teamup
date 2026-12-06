package packageacquire

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// StageInventory is the exact set of installer acquisition paths found under
// .teamup. It is also used by destroy's strict, read-only inventory.
type StageInventory struct {
	Roots       []string
	Files       []string
	Directories []string
	identities  map[string]stageIdentity
}

// VerifyDirectory checks that a planned stage directory is still the same
// private file identity before destroy removes it, even after the state directory moves.
func (inventory StageInventory) VerifyDirectory(inspectedPath, currentPath string) error {
	expected, ok := inventory.identities[inspectedPath]
	if !ok || !expected.mode.IsDir() {
		return fmt.Errorf("acquisition stage directory was not inspected: %q", inspectedPath)
	}
	return verifyStagePath(currentPath, expected)
}

// HasDirectory reports whether the path was one of the inspected stage dirs.
func (inventory StageInventory) HasDirectory(path string) bool {
	identity, ok := inventory.identities[path]
	return ok && identity.mode.IsDir()
}

type stageIdentity struct {
	device uint64
	inode  uint64
	mode   fs.FileMode
	size   int64
	hash   string
}

// InspectStages recognizes only private, bounded acquisition stages with the
// random names and file types created by Download and Unpack. An altered or
// unrecognized stage is retained and reported, never guessed from its age.
func InspectStages(stateDir string) (StageInventory, error) {
	inventory := StageInventory{identities: make(map[string]stageIdentity)}
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		return inventory, err
	}
	for _, entry := range entries {
		var total int64
		name := entry.Name()
		isDownload := strings.HasPrefix(name, ".download-")
		isPackage := strings.HasPrefix(name, ".package-")
		if !isDownload && !isPackage {
			continue
		}
		prefix := ".package-"
		if isDownload {
			prefix = ".download-"
		}
		if !validStageName(name, prefix) {
			return StageInventory{}, fmt.Errorf("unrecognized acquisition stage name %q", name)
		}
		root := filepath.Join(stateDir, name)
		inventory.Roots = append(inventory.Roots, root)
		if isDownload {
			info, err := os.Lstat(root)
			if err != nil {
				return StageInventory{}, err
			}
			if err := inspectStageFile(info, root, &total, maxArchiveBytes+1); err != nil {
				return StageInventory{}, err
			}
			identity, err := identifyStagePath(root, info)
			if err != nil {
				return StageInventory{}, err
			}
			inventory.identities[root] = identity
			inventory.Files = append(inventory.Files, root)
			continue
		}
		count := 0
		err := filepath.WalkDir(root, func(path string, item fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			count++
			if count > 8192 {
				return fmt.Errorf("acquisition stage %q has too many paths", name)
			}
			info, err := os.Lstat(path)
			if err != nil {
				return err
			}
			if item.IsDir() {
				if err := inspectStageDirectory(info, path); err != nil {
					return err
				}
				identity, err := identifyStagePath(path, info)
				if err != nil {
					return err
				}
				inventory.identities[path] = identity
				inventory.Directories = append(inventory.Directories, path)
				return nil
			}
			if err := inspectStageFile(info, path, &total, maxUnpackedBytes); err != nil {
				return err
			}
			identity, err := identifyStagePath(path, info)
			if err != nil {
				return err
			}
			inventory.identities[path] = identity
			inventory.Files = append(inventory.Files, path)
			return nil
		})
		if err != nil {
			return StageInventory{}, err
		}
	}
	return inventory, nil
}

// CleanupStages removes stages only while the caller holds the project
// acquisition lock. It never follows symlinks or recursively removes an
// uninspected directory.
func CleanupStages(stateDir string) ([]string, error) {
	inventory, err := InspectStages(stateDir)
	if err != nil {
		return nil, err
	}
	for _, path := range inventory.Files {
		if err := verifyStagePath(path, inventory.identities[path]); err != nil {
			return nil, err
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	sort.Slice(inventory.Directories, func(i, j int) bool {
		return len(inventory.Directories[i]) > len(inventory.Directories[j])
	})
	for _, path := range inventory.Directories {
		if err := verifyStagePath(path, inventory.identities[path]); err != nil {
			return nil, err
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	return inventory.Roots, nil
}

func validStageName(name, prefix string) bool {
	suffix, ok := strings.CutPrefix(name, prefix)
	if !ok || len(suffix) < 6 {
		return false
	}
	for _, char := range suffix {
		if !((char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9')) {
			return false
		}
	}
	return true
}
