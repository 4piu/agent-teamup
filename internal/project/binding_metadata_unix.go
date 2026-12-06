//go:build !windows

package project

import (
	"fmt"
	"io/fs"
	"os"
)

func validateBindingMetadata(_ string, _ *os.File, info fs.FileInfo) error {
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("binding permissions %04o expose it to group or other users", info.Mode().Perm())
	}
	if err := validateBindingOwner(info); err != nil {
		return err
	}
	return nil
}

func openBinding(path string) (*os.File, error) { return os.Open(path) }
