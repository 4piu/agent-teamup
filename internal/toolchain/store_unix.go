//go:build !windows

package toolchain

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/4piu/agent-teamup/internal/project"
)

func lock(root string) (func(), error) {
	if err := validateRoot(root); err != nil {
		return nil, err
	}
	run := filepath.Join(root, ".teamup", "run")
	if err := project.MakePrivateDirectoryIfAbsent(run); err != nil {
		return nil, fmt.Errorf("prepare toolchain directory: %w", err)
	}
	path := filepath.Join(root, ".teamup", "run", "toolchain.lock")
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open toolchain lock: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err == nil {
		err = checkRegular(info)
	}
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("toolchain lock: %w", err)
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		file.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(fd, syscall.LOCK_UN); _ = file.Close() }, nil
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func isExecutable(_ string, info os.FileInfo) bool { return info.Mode()&0o111 != 0 }

func readPin(path string) ([]byte, error)    { return os.ReadFile(path) }
func replacePin(source, target string) error { return os.Rename(source, target) }
