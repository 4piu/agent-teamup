package localruntime

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/project"
)

func ProjectLockDirectory(_, projectID string) (string, error) {
	if err := identity.Validate(projectID, "prj"); err != nil {
		return "", err
	}
	base := os.Getenv("LOCALAPPDATA")
	if !filepath.IsAbs(base) {
		return "", errors.New("LOCALAPPDATA must name an absolute directory")
	}
	return filepath.Join(base, "Teamup", "locks", projectID), nil
}

func PrepareProjectLocks(root, projectID string) (string, error) {
	dir, err := ProjectLockDirectory(root, projectID)
	if err != nil {
		return "", err
	}
	locks := filepath.Dir(dir)
	for _, path := range []string{filepath.Dir(locks), locks, dir} {
		if err := project.MakePrivateDirectory(path); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// CheckProjectAfterLock refuses an operation that waited through a delete.
func CheckProjectAfterLock(root, projectID string) error {
	_, err := validateProjectRoot(root, projectID)
	return err
}

// ResolvePathsForLock prepares lock paths. On Windows it leaves the project
// state untouched until the caller has acquired its external lock.
func ResolvePathsForLock(root, projectID string) (Paths, error) {
	return resolvePaths(root, projectID, false)
}

// PreparePathsAfterLock validates the binding again before creating state.
func PreparePathsAfterLock(paths Paths) error {
	if err := CheckProjectAfterLock(paths.ProjectRoot, paths.ProjectID); err != nil {
		return err
	}
	return ensureProjectDirectories(paths.ConfigDir, os.Geteuid())
}
