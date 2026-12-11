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
	"time"

	"github.com/4piu/agent-teamup/internal/plugins"
)

func checkDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() {
		return fmt.Errorf("unsafe plugin directory %s", path)
	}
	var permission *plugins.PathPermissionError
	switch {
	case stat.Uid != uint32(os.Geteuid()):
		permission = &plugins.PathPermissionError{Folder: path, ForeignOwner: true}
	case info.Mode().Perm()&0o022 != 0:
		permission = &plugins.PathPermissionError{Folder: path}
	}
	if permission != nil {
		return unsafeDirectoryError{path: path, cause: permission}
	}
	return nil
}

type unsafeDirectoryError struct {
	path  string
	cause error
}

func (e unsafeDirectoryError) Error() string { return "unsafe plugin directory " + e.path }
func (e unsafeDirectoryError) Unwrap() error { return e.cause }

func checkRegular(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o022 != 0 {
		return errors.New("file must be a regular, owned, non-publicly-writable file")
	}
	return nil
}

func ensurePrivateDirectory(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return checkDirectory(path)
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func safeBundleMember(_ string, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0o022 == 0
}
func singleLink(_ string, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}
func bundleExecutable(_ string, info os.FileInfo) bool      { return info.Mode().Perm()&0o100 != 0 }
func configExecutable(_ string, info os.FileInfo) bool      { return info.Mode().Perm()&0o111 != 0 }
func publishedMode(info os.FileInfo, mode os.FileMode) bool { return info.Mode().Perm() == mode }
func privateDirectoryMode(info os.FileInfo) bool            { return info.Mode().Perm() == 0o700 }
func privateFileMode(info os.FileInfo) bool                 { return info.Mode().Perm()&0o077 == 0 }
func allowedPublishedModes(info os.FileInfo, modes map[os.FileMode]bool) bool {
	return modes[info.Mode().Perm()]
}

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
