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

var coreCopyName = regexp.MustCompile(`^teamup-core-[0-9a-f]{16}\.exe$`)

func coreRunDirectory(projectID string) (string, error) {
	locks, err := localruntime.ProjectLockDirectory("", projectID)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(filepath.Dir(locks)), "run", projectID), nil
}

// CoreForLaunch prepares the verified project's core outside the tree that
// delete stages. The pinned binary remains the authority.
func CoreForLaunch(root, projectID, pinned string) (string, error) {
	doc, err := Read(root)
	if err != nil {
		return "", err
	}
	return coreForLaunch(projectID, pinned, doc.Core.ExecutableSHA256)
}

func coreForProbe(root, pinned, digest string) (string, error) {
	binding, err := project.ReadBinding(filepath.Join(root, ".teamup", "project.json"))
	if err != nil {
		return "", err
	}
	return coreForLaunch(binding.ProjectID, pinned, digest)
}

func coreForLaunch(projectID, pinned, digest string) (string, error) {
	dir, err := coreRunDirectory(projectID)
	if err != nil {
		return "", err
	}
	run := filepath.Dir(dir)
	for _, path := range []string{filepath.Dir(run), run, dir} {
		if err := project.MakePrivateDirectory(path); err != nil {
			return "", err
		}
	}
	sweepRetiredCoreDirectories(run, projectID)
	target := filepath.Join(dir, "teamup-core-"+digest[:16]+".exe")
	matches, err := checkCoreCopy(target, digest)
	if errors.Is(err, os.ErrNotExist) {
		if err := publishCoreCopy(pinned, target, digest); err != nil {
			return "", err
		}
		matches, err = checkCoreCopy(target, digest)
	}
	if err != nil {
		return "", err
	}
	if !matches {
		return "", errors.Join(fmt.Errorf("cached core %s does not match toolchain SHA-256", target), os.Remove(target))
	}
	removeCoreCopies(dir, filepath.Base(target))
	return target, nil
}

func publishCoreCopy(source, target, digest string) error {
	in, err := project.OpenPrivatePath(source, windows.GENERIC_READ, windows.OPEN_EXISTING, false)
	if err != nil {
		return err
	}
	defer in.Close()
	temp, err := os.CreateTemp(filepath.Dir(target), ".core-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, copyErr := io.Copy(temp, in)
	if err := errors.Join(copyErr, temp.Sync(), temp.Close()); err != nil {
		return err
	}
	matches, err := checkCoreCopy(temp.Name(), digest)
	if err != nil {
		return err
	}
	if !matches {
		return errors.New("copied core does not match toolchain SHA-256")
	}
	err = localruntime.RenameExclusive(temp.Name(), target)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_FILE_EXISTS) {
		return nil // The caller verifies the winner.
	}
	return err
}

func checkCoreCopy(path, digest string) (bool, error) {
	if err := project.CheckPrivatePath(path, false); err != nil {
		return false, err
	}
	actual, err := SHA256File(path)
	return actual == digest, err
}

func IsVerifiedCoreCopy(root, projectID, invoked string) bool {
	dir, err := coreRunDirectory(projectID)
	if err != nil || !strings.EqualFold(filepath.Dir(invoked), dir) || project.CheckPrivatePath(dir, true) != nil {
		return false
	}
	doc, err := Read(root)
	if err != nil {
		return false
	}
	digest := doc.Core.ExecutableSHA256
	if filepath.Base(invoked) != "teamup-core-"+digest[:16]+".exe" {
		return false
	}
	matches, err := checkCoreCopy(invoked, digest)
	return err == nil && matches
}

// RetireCoreCopies removes this project's cached cores. Windows keeps a
// running image locked, so mark the directory for the next launch's sweep.
func RetireCoreCopies(projectID string) error {
	dir, err := coreRunDirectory(projectID)
	if err != nil {
		return err
	}
	if err := project.CheckPrivatePath(dir, true); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	marker := filepath.Join(dir, retiredCoreDirectoryMarker)
	file, err := project.OpenPrivatePath(marker, windows.GENERIC_WRITE, windows.OPEN_ALWAYS, false)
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
	if project.CheckPrivatePath(dir, true) != nil || project.CheckPrivatePath(marker, false) != nil {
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
		if entry.Name() != keep && coreCopyName.MatchString(entry.Name()) {
			path := filepath.Join(dir, entry.Name())
			if project.CheckPrivatePath(path, false) == nil {
				_ = os.Remove(path)
			}
		}
	}
}
