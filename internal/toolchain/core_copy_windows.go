package toolchain

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

const retiredCoreDirectoryMarker = ".deleted"

var coreCopyName = regexp.MustCompile(`(?i)^teamup-core-[0-9a-f]{16}-[0-9a-f]{16}\.exe$`)
var retiredCopyName = regexp.MustCompile(`(?i)^teamup-core-[0-9a-f]{16}\.exe$`)

// IsCoreCopyName recognizes running and retired image names for maintenance.
func IsCoreCopyName(name string) bool {
	return coreCopyName.MatchString(name) || retiredCopyName.MatchString(name)
}

func coreRunDirectory(projectID string) (string, error) {
	locks, err := localruntime.ProjectLockDirectory("", projectID)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(filepath.Dir(locks)), "run", projectID), nil
}

func prepareCoreCopy(root, pinned string) (string, error) {
	binding, err := project.ReadBinding(filepath.Join(root, ".teamup", "project.json"))
	if err != nil {
		return "", err
	}
	return coreForLaunch(binding.ProjectID, pinned)
}

func coreForLaunch(projectID, pinned string) (string, error) {
	dir, err := coreRunDirectory(projectID)
	if err != nil {
		return "", err
	}
	run := filepath.Dir(dir)
	for _, path := range []string{filepath.Dir(run), run, dir} {
		if err := project.MakePrivateDirectoryIfAbsent(path); err != nil {
			return "", err
		}
	}
	sweepRetiredCoreDirectories(run, projectID)
	sourceInfo, err := os.Stat(pinned)
	if err != nil {
		return "", err
	}
	if err := checkRegular(sourceInfo); err != nil {
		return "", err
	}
	// A new generation has its own path even if Windows still has the old image open.
	name := fmt.Sprintf("teamup-core-%016x-%016x.exe", uint64(sourceInfo.Size()), uint64(sourceInfo.ModTime().UnixNano()))
	target := filepath.Join(dir, name)
	copyInfo, err := os.Stat(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if copyInfo != nil && !copyInfo.Mode().IsRegular() {
		return "", fmt.Errorf("launch copy %s must be a regular file; move the current item aside", target)
	}
	if !sameCoreCopyMetadata(sourceInfo, copyInfo) {
		if err := publishCoreCopy(pinned, target, sourceInfo, copyInfo != nil); err != nil {
			return "", err
		}
	}
	removeCoreCopies(dir, filepath.Base(target))
	return target, nil
}

func sameCoreCopyMetadata(source, copy os.FileInfo) bool {
	return copy != nil && copy.Mode().IsRegular() && copy.Size() == source.Size() && copy.ModTime().Equal(source.ModTime())
}

func publishCoreCopy(source, target string, sourceInfo os.FileInfo, replacing bool) error {
	in, err := project.OpenStateFile(source, windows.GENERIC_READ, windows.OPEN_EXISTING)
	if err != nil {
		return err
	}
	defer in.Close()
	temp, err := project.CreatePrivateTemp(filepath.Dir(target), ".core-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, copyErr := io.Copy(temp, in)
	if err := errors.Join(copyErr, temp.Sync(), temp.Close()); err != nil {
		return err
	}
	if err := os.Chtimes(temp.Name(), sourceInfo.ModTime(), sourceInfo.ModTime()); err != nil {
		return err
	}
	if replacing {
		return replacePin(temp.Name(), target)
	}
	err = localruntime.RenameExclusive(temp.Name(), target)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_FILE_EXISTS) {
		// Another launcher can publish the same generation while we copy it.
		if winner, statErr := os.Stat(target); statErr == nil && sameCoreCopyMetadata(sourceInfo, winner) {
			return nil
		}
	}
	return err
}

func IsCoreCopy(projectID, invoked string) bool {
	dir, err := coreRunDirectory(projectID)
	return err == nil && strings.EqualFold(filepath.Dir(invoked), dir) && coreCopyName.MatchString(filepath.Base(invoked))
}

// RetireCoreCopies removes this project's cached cores. Windows keeps a
// running image locked, so mark the directory for the next launch's sweep.
func RetireCoreCopies(projectID string) error {
	dir, err := coreRunDirectory(projectID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	marker := filepath.Join(dir, retiredCoreDirectoryMarker)
	file, err := project.OpenStateFile(marker, windows.GENERIC_WRITE, windows.OPEN_ALWAYS)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	sweepRetiredCoreDirectory(dir)
	return nil
}

func sweepRetiredCoreDirectories(run, currentProjectID string) {
	entries, _ := os.ReadDir(run)
	for _, entry := range entries {
		if entry.Name() != currentProjectID && entry.IsDir() && identity.Validate(entry.Name(), "prj") == nil {
			sweepRetiredCoreDirectory(filepath.Join(run, entry.Name()))
		}
	}
}

func sweepRetiredCoreDirectory(dir string) {
	marker := filepath.Join(dir, retiredCoreDirectoryMarker)
	if info, err := os.Stat(marker); err != nil || !info.Mode().IsRegular() {
		return
	}
	removeCoreCopies(dir, "")
	entries, err := os.ReadDir(dir)
	if err == nil && len(entries) == 1 && entries[0].Name() == retiredCoreDirectoryMarker {
		if os.Remove(marker) == nil {
			_ = os.Remove(dir)
		}
	}
}

func removeCoreCopies(dir, keep string) {
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if entry.Name() != keep && IsCoreCopyName(entry.Name()) {
			path := filepath.Join(dir, entry.Name())
			if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
				_ = os.Remove(path)
			}
		}
	}
}
