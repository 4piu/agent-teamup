//go:build !windows

package toolchain

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func lock(root string) (func(), error) {
	if err := validateRoot(root); err != nil {
		return nil, err
	}
	run := filepath.Join(root, ".teamup", "run")
	if err := os.Mkdir(run, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("create toolchain runtime directory: %w", err)
	}
	info, err := os.Lstat(run)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o700 {
		return nil, errors.New("unsafe toolchain runtime directory")
	}
	path := filepath.Join(root, ".teamup", "run", "toolchain.lock")
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open toolchain lock: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	info, err = file.Stat()
	if err == nil {
		err = checkOwnedRegular(path, info)
	}
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("unsafe toolchain lock: %w", err)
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

func checkOwnedRegular(_ string, info os.FileInfo) error {
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("path is not a regular file")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return errors.New("file is not owned by current user")
	}
	if info.Mode().Perm()&0o022 != 0 {
		return errors.New("file is writable by group or others")
	}
	return nil
}

func isExecutable(_ string, info os.FileInfo) bool { return info.Mode()&0o111 != 0 }

func readPin(path string) ([]byte, error)    { return os.ReadFile(path) }
func replacePin(source, target string) error { return os.Rename(source, target) }
