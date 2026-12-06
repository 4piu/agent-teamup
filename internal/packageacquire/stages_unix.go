//go:build !windows

package packageacquire

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"syscall"
)

func inspectStageDirectory(info os.FileInfo, path string) error {
	if !info.IsDir() || info.Mode().Perm() != 0o700 || !ownedStagePath(info) {
		return fmt.Errorf("unsafe acquisition stage directory %q", path)
	}
	return nil
}

func inspectStageFile(info os.FileInfo, path string, total *int64, limit int64) error {
	mode := info.Mode().Perm()
	if !info.Mode().IsRegular() || (mode != 0o600 && mode != 0o700) || !ownedStagePath(info) {
		return fmt.Errorf("unsafe acquisition stage file %q", path)
	}
	if info.Size() < 0 || info.Size() > limit || *total > limit-info.Size() {
		return fmt.Errorf("acquisition stage %q exceeds size limit", path)
	}
	*total += info.Size()
	return nil
}

func ownedStagePath(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && (!info.Mode().IsRegular() || stat.Nlink == 1)
}

func identifyStagePath(path string, info os.FileInfo) (stageIdentity, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return stageIdentity{}, fmt.Errorf("cannot identify acquisition stage %q", path)
	}
	identity := stageIdentity{device: uint64(stat.Dev), inode: stat.Ino, mode: info.Mode(), size: info.Size()}
	if !info.Mode().IsRegular() {
		return identity, nil
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return stageIdentity{}, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return stageIdentity{}, fmt.Errorf("acquisition stage changed during inspection: %q", path)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return stageIdentity{}, err
	}
	identity.hash = hex.EncodeToString(hash.Sum(nil))
	return identity, nil
}

func verifyStagePath(path string, expected stageIdentity) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || uint64(stat.Dev) != expected.device || stat.Ino != expected.inode || info.Mode() != expected.mode {
		return fmt.Errorf("acquisition stage changed before removal: %q", path)
	}
	if info.Mode().IsRegular() {
		if !ownedStagePath(info) || info.Size() != expected.size {
			return fmt.Errorf("acquisition stage changed before removal: %q", path)
		}
		actual, err := identifyStagePath(path, info)
		if err != nil || actual.hash != expected.hash {
			return fmt.Errorf("acquisition stage contents changed before removal: %q", path)
		}
	}
	return nil
}
