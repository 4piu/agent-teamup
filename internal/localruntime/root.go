//go:build linux

package localruntime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func validateRootName(root string) error {
	if root == "" || len(root) > 4096 || !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return errors.New("local runtime: invalid project_root")
	}
	return nil
}

// RootFileIdentity measures the folder identity without creating any files.
func RootFileIdentity(root string) (uint64, uint64, error) {
	info, err := os.Stat(root)
	if err != nil {
		return 0, 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() {
		return 0, 0, errors.New("local runtime: project root is not a directory")
	}
	return uint64(stat.Dev), stat.Ino, nil
}

// RootRefusalError is a copy or moved-folder refusal that callers must preserve.
type RootRefusalError struct{ Message string }

func (err *RootRefusalError) Error() string { return err.Message }

// IsRootRefusal identifies errors whose user-facing text must reach the caller.
func IsRootRefusal(err error) bool { var refusal *RootRefusalError; return errors.As(err, &refusal) }

// CheckProjectRoot refuses another copy and, unless stopping, a moved folder.
// The recorded name is deliberately not resolved: it can name a moved folder.
func CheckProjectRoot(caller, server string, device, inode uint64, stopping bool) error {
	if err := validateRootName(server); err != nil {
		return err
	}
	if caller == server {
		return nil
	}
	gotDevice, gotInode, err := RootFileIdentity(caller)
	if err != nil {
		return err
	}
	if gotDevice == device && gotInode == inode {
		if stopping {
			return nil
		}
		return &RootRefusalError{Message: fmt.Sprintf("This room's folder was moved from %s while its server ran. Stop it with teamup server down, then use it again.", server)}
	}
	return &RootRefusalError{Message: fmt.Sprintf("Another copy of this room is running from %s. Stop it there with teamup server down before using this copy.", server)}
}
