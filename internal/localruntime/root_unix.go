//go:build linux || darwin

package localruntime

import (
	"errors"
	"os"
	"syscall"
)

// RootFileIdentity measures the folder identity without creating any files.
func RootFileIdentity(root string) (uint64, uint64, error) {
	info, err := os.Stat(root)
	if err != nil {
		return 0, 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() {
		return 0, 0, errors.New("local runtime: project root is not a directory")
	}
	return uint64(stat.Dev), stat.Ino, nil
}
