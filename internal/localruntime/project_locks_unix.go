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
