package testenv

import (
	"os"
	"path/filepath"
)

// IsNestedGitRepository reports whether a directory below root is a Git
// checkout of its own, including a linked worktree with a .git file.
func IsNestedGitRepository(root, dir string) bool {
	if root == dir {
		return false
	}
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}
