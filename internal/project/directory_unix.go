//go:build !windows

package project

import (
	"os"
)

func ensurePrivateDirectory(path string) error { return MakePrivateDirectoryIfAbsent(path) }

// CreatePrivateDirectory creates a directory private to the current user.
func CreatePrivateDirectory(path string) error { return os.Mkdir(path, 0o700) }

// CreatePrivateTemp creates a private file with a unique name starting with prefix.
func CreatePrivateTemp(dir, prefix string) (*os.File, error) {
	return os.CreateTemp(dir, prefix)
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

// CreatePrivateFile exclusively creates a new private file for writing.
func CreatePrivateFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}
