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

// executableByInstaller reports whether the account installing can run the
// file, judged on the file itself with the owner and group it really has.
var executableByInstaller = func(path string, _ os.FileInfo) bool {
	return syscall.Access(path, 1) == nil
}
