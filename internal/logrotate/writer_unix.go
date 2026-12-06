//go:build !windows

package logrotate

import (
	"os"
	"syscall"
)

func private(_ string, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0077 == 0 && info.Mode()&os.ModeSymlink == 0
}

func openLog(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
}
func lockLog(file *os.File) error        { return syscall.Flock(int(file.Fd()), syscall.LOCK_EX) }
func unlockLog(file *os.File) error      { return syscall.Flock(int(file.Fd()), syscall.LOCK_UN) }
func redirectStderr(file *os.File) error { return syscall.Dup2(int(file.Fd()), 2) }

const closeLogAfterLine = false

func makeLogDirectory(directory string) error {
	return os.MkdirAll(directory, 0700)
}
