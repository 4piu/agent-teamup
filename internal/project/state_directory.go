package project

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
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

// MakePrivateDirectoryTree creates missing parents with private permissions.
func MakePrivateDirectoryTree(path string) error {
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	if err == nil {
		if !info.IsDir() {
			return &os.PathError{Op: "check directory", Path: path, Err: errors.New("not a directory")}
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if parent := filepath.Dir(path); parent != path {
		if err := MakePrivateDirectoryTree(parent); err != nil {
			return err
		}
	}
	return MakePrivateDirectoryIfAbsent(path)
}

// CreatePrivateTempDirectory creates a private directory with a random suffix.
func CreatePrivateTempDirectory(dir, prefix string) (string, error) {
	for {
		path := filepath.Join(dir, prefix+rand.Text())
		if err := CreatePrivateDirectory(path); err == nil {
			return path, nil
		} else if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
}
