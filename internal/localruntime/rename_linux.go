package localruntime

import "golang.org/x/sys/unix"

// RenameExclusive renames source without replacing an existing destination.
func RenameExclusive(source, destination string) error {
	return unix.Renameat2(unix.AT_FDCWD, source, unix.AT_FDCWD, destination, unix.RENAME_NOREPLACE)
}
