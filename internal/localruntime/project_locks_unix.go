//go:build !windows

package localruntime

import "path/filepath"

func ProjectLockDirectory(root, _ string) (string, error) {
	return filepath.Join(root, ".teamup", "run"), nil
}

func PrepareProjectLocks(root, projectID string) (string, error) {
	return ProjectLockDirectory(root, projectID)
}

func CheckProjectAfterLock(string, string) error { return nil }

// ResolvePathsForLock prepares lock paths. On Windows it leaves the project
// state untouched until the caller has acquired its external lock.
func ResolvePathsForLock(root, projectID string) (Paths, error) {
	return resolvePaths(root, projectID, true)
}

// PreparePathsAfterLock is a no-op because Unix locks are in project state.
func PreparePathsAfterLock(Paths) error { return nil }
