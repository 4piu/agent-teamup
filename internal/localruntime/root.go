package localruntime

import (
	"errors"
	"fmt"
	"path/filepath"
)

func validateRootName(root string) error {
	if root == "" || len(root) > 4096 || !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return errors.New("local runtime: invalid project_root")
	}
	return nil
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
		return &RootRefusalError{Message: fmt.Sprintf("This room's folder was moved from %s while its server ran. Stop it with teamup stop, then use it again.", server)}
	}
	return &RootRefusalError{Message: fmt.Sprintf("Another copy of this room is running from %s. Stop it there with teamup stop before using this copy.", server)}
}
