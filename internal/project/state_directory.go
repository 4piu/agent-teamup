package project

import (
	"errors"
	"os"
)

// CheckDirectory checks that path is a real directory.
func CheckDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return &os.PathError{Op: "check directory", Path: path, Err: errors.New("not a real directory")}
	}
	return nil
}

// MakePrivateDirectoryIfAbsent creates a private directory or uses an existing
// directory with its current permissions.
func MakePrivateDirectoryIfAbsent(path string) error {
	if err := CreatePrivateDirectory(path); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return &os.PathError{Op: "check directory", Path: path, Err: errors.New("not a directory")}
		}
	}
	return nil
}
