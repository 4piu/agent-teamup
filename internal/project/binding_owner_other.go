//go:build !aix && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris

package project

import "io/fs"

// Platforms without a portable numeric owner in fs.FileInfo still enforce the
// binding's no-group/no-other permission rule.
func validateBindingOwner(fs.FileInfo) error {
	return nil
}
