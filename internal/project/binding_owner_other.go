//go:build !aix && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris

package project

import "io/fs"

// Platforms without a portable numeric owner in fs.FileInfo use their native binding check.
func validateBindingOwner(fs.FileInfo) error {
	return nil
}
