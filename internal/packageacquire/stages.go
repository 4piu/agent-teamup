package packageacquire

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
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
// private inode immediately before destroy removes it.
func (inventory StageInventory) VerifyDirectory(path string) error {
	expected, ok := inventory.identities[path]
	if !ok || !expected.mode.IsDir() {
		return fmt.Errorf("acquisition stage directory was not inspected: %q", path)
	}
	return verifyStagePath(path, expected)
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

func inspectStageDirectory(info os.FileInfo, path string) error {
	if !info.IsDir() || info.Mode().Perm() != 0o700 || !ownedStagePath(info) {
		return fmt.Errorf("unsafe acquisition stage directory %q", path)
	}
	return nil
}

func inspectStageFile(info os.FileInfo, path string, total *int64, limit int64) error {
	mode := info.Mode().Perm()
	if !info.Mode().IsRegular() || (mode != 0o600 && mode != 0o700) || !ownedStagePath(info) {
		return fmt.Errorf("unsafe acquisition stage file %q", path)
	}
	if info.Size() < 0 || info.Size() > limit || *total > limit-info.Size() {
		return fmt.Errorf("acquisition stage %q exceeds size limit", path)
	}
	*total += info.Size()
	return nil
}

func ownedStagePath(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && (!info.Mode().IsRegular() || stat.Nlink == 1)
}

func identifyStagePath(path string, info os.FileInfo) (stageIdentity, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return stageIdentity{}, fmt.Errorf("cannot identify acquisition stage %q", path)
	}
	identity := stageIdentity{device: uint64(stat.Dev), inode: stat.Ino, mode: info.Mode(), size: info.Size()}
	if !info.Mode().IsRegular() {
		return identity, nil
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return stageIdentity{}, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return stageIdentity{}, fmt.Errorf("acquisition stage changed during inspection: %q", path)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return stageIdentity{}, err
	}
	identity.hash = hex.EncodeToString(hash.Sum(nil))
	return identity, nil
}

func verifyStagePath(path string, expected stageIdentity) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || uint64(stat.Dev) != expected.device || stat.Ino != expected.inode || info.Mode() != expected.mode {
		return fmt.Errorf("acquisition stage changed before removal: %q", path)
	}
	if info.Mode().IsRegular() {
		if !ownedStagePath(info) || info.Size() != expected.size {
			return fmt.Errorf("acquisition stage changed before removal: %q", path)
		}
		actual, err := identifyStagePath(path, info)
		if err != nil || actual.hash != expected.hash {
			return fmt.Errorf("acquisition stage contents changed before removal: %q", path)
		}
	}
	return nil
}
