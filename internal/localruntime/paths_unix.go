//go:build linux || darwin

package localruntime

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func ensureSecureDirectory(path string, euid int) error {
	created := false
	err := os.Mkdir(path, 0o700)
	if err == nil {
		created = true
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}

	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	if created {
		if err := syscall.Fchmod(fd, 0o700); err != nil {
			return err
		}
	}
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return err
	}
	return validateSecureStat(path, &stat, euid)
}

func validateSecureDirectory(path string, euid int) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("not a real directory")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot determine directory ownership")
	}
	return validateSecureStat(path, stat, euid)
}

func validateSecureStat(path string, stat *syscall.Stat_t, euid int) error {
	if stat.Uid != uint32(euid) {
		return fmt.Errorf("%s is not owned by effective UID %d", path, euid)
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return fmt.Errorf("%s is not a directory", path)
	}
	if stat.Mode&0o777 != 0o700 {
		return fmt.Errorf("%s mode is %04o, want 0700", path, stat.Mode&0o777)
	}
	return nil
}
