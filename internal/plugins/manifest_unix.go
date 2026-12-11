//go:build !windows

package plugins

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

func openManifest(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open plugin manifest: %w", err)
	}
	return os.NewFile(uintptr(fd), path), nil
}

// The member name only matters on Windows, where it must name a program.
func checkManifestExecutable(_, path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect executable: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("executable is not a regular file")
	}
	_, err = exec.LookPath(path)
	if errors.Is(err, os.ErrPermission) {
		return errEntrypointNotExecutable
	}
	return err
}
