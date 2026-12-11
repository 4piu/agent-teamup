//go:build !windows

package packageacquire

import (
	"fmt"
	"os"
	"syscall"
)

func inspectStageDirectory(info os.FileInfo, path string) error {
	if !info.IsDir() {
		return fmt.Errorf("acquisition stage %q must be a directory", path)
	}
	return nil
}

func inspectStageFile(info os.FileInfo, path string, total *int64, limit int64) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("acquisition stage %q must be a regular file", path)
	}
	if info.Size() < 0 || info.Size() > limit || *total > limit-info.Size() {
		return fmt.Errorf("acquisition stage %q exceeds size limit", path)
	}
	*total += info.Size()
	return nil
}

func identifyStagePath(path string, info os.FileInfo) (stageIdentity, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return stageIdentity{}, fmt.Errorf("cannot identify acquisition stage %q", path)
	}
	return stageIdentity{device: uint64(stat.Dev), inode: stat.Ino, mode: info.Mode().Type()}, nil
}

// verifyStagePath checks that the path is still the same file or folder that
// was inspected; its contents are the person's to edit.
func verifyStagePath(path string, expected stageIdentity) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || uint64(stat.Dev) != expected.device || stat.Ino != expected.inode || info.Mode().Type() != expected.mode {
		return fmt.Errorf("acquisition stage changed before removal: %q", path)
	}
	return nil
}
