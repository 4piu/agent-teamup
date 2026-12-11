//go:build !windows

package webserver

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func serverLockDirectory(root, _ string) (string, error) { return DataDirectory(root), nil }

func lockContention(err error) bool {
	return errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN)
}

func trySharedLock(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_SH|unix.LOCK_NB)
}

var errStatusNotPrivate = errors.New("Web UI server status is not private")

func invalidStatusFile(err error) bool {
	return errors.Is(err, errStatusNotPrivate) || errors.Is(err, unix.ELOOP)
}

func directoryNotEmpty(err error) bool {
	return errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST)
}

func privateStatus(stat unix.Stat_t) bool {
	return stat.Uid == uint32(os.Geteuid()) && stat.Mode&0o777 == 0o600 && stat.Mode&unix.S_IFMT == unix.S_IFREG
}

func openStatus(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		var stat unix.Stat_t
		if errors.Is(err, unix.EACCES) && unix.Lstat(path, &stat) == nil && !privateStatus(stat) {
			return nil, errStatusNotPrivate
		}
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = file.Close()
		return nil, err
	}
	if !privateStatus(stat) {
		_ = file.Close()
		return nil, errStatusNotPrivate
	}
	return file, nil
}
