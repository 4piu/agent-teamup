//go:build !windows

package configprovider

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// readChecked reads one file with today's checks: no symlink, a regular file
// owned by the effective user with no group or other permission bits, and
// within its size cap. A missing file returns (nil, false, nil).
func readChecked(root, name string) ([]byte, bool, error) {
	full := filepath.Join(root, filepath.FromSlash(name))
	fd, err := syscall.Open(full, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ENOENT) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("cannot be opened: %v", unwrapErrno(err))
	}
	file := os.NewFile(uintptr(fd), full)
	defer file.Close()
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return nil, false, err
	}
	limit := fileLimit(name)
	switch {
	case stat.Mode&syscall.S_IFMT != syscall.S_IFREG:
		return nil, false, errors.New("is not a regular file")
	case stat.Uid != uint32(os.Geteuid()):
		return nil, false, errors.New("is not owned by the user running the room")
	case stat.Mode&0o077 != 0:
		return nil, false, errors.New("must not be readable or writable by group or others (use mode 0600)")
	case stat.Size > int64(limit):
		return nil, false, fmt.Errorf("is larger than %d bytes", limit)
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, false, fmt.Errorf("cannot be read: %v", err)
	}
	return data, true, nil
}

func ensureRoot(root string) error {
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return os.MkdirAll(root, 0o700)
	}
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o077 != 0 {
		return errors.New("must be a real folder owned by the user with mode 0700")
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
