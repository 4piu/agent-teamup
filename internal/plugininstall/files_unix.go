//go:build !windows

package plugininstall

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/4piu/agent-teamup/internal/project"
	"time"
)

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func bundleExecutable(_ string, info os.FileInfo) bool { return info.Mode().Perm()&0o100 != 0 }
func configExecutable(_ string, info os.FileInfo) bool { return info.Mode().Perm()&0o111 != 0 }
func endpointCleanupBarrier(socketPath string) string {
	connection, err := net.DialTimeout("unix", socketPath, 200*time.Millisecond)
	if err == nil {
		_ = connection.Close()
		return "server endpoint remains bound"
	}
	if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
		return ""
	}
	return fmt.Sprintf("server endpoint absence could not be verified: %v", err)
}

func safeRelative(value string) bool {
	return value != "" && value != "." && value != ".." && !filepath.IsAbs(value) &&
		filepath.Clean(value) == value && !strings.HasPrefix(value, ".."+string(filepath.Separator)) && !strings.Contains(value, "\\")
}

func sealBundleFile(path string, mode os.FileMode) error {
	if err := os.Chmod(path, mode); err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

func ensurePrivateDirectory(path string) error { return project.MakePrivateDirectoryIfAbsent(path) }

// removeBundleFiles has nothing to do here: removing a file by name needs no
// change to the file.
func removeBundleFiles(string) error { return nil }

// openRegularFile opens a file without waiting for a writer, so a pipe cannot
// block it, and returns the handle's own description. Only a regular file is
// returned.
func openRegularFile(path string) (*os.File, os.FileInfo, error) {
	descriptor, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(descriptor), path)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		if err == nil {
			err = errors.New("not a regular file")
		}
		return nil, nil, err
	}
	return file, info, nil
}
