//go:build !windows

package destroy

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func stageStateDirectory(_ context.Context, source, destination string) error {
	if err := localruntime.RenameExclusive(source, destination); err != nil {
		return fmt.Errorf("destroy: stage state directory: %w", err)
	}
	return nil
}

func acquireToolchainLock(ctx context.Context, path string) (func(), error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	closeOnError := func(err error) (func(), error) {
		file.Close()
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		return closeOnError(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o022 != 0 {
		return closeOnError(errors.New("unsafe toolchain lock file"))
	}
	pathInfo, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, pathInfo) {
		return closeOnError(errors.New("toolchain lock changed while opening"))
	}
	for {
		if err := ctx.Err(); err != nil {
			return closeOnError(err)
		}
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			pathInfo, statErr := os.Lstat(path)
			if statErr != nil || !os.SameFile(info, pathInfo) {
				return closeOnError(errors.New("toolchain lock changed while waiting"))
			}
			return func() { _ = syscall.Flock(fd, syscall.LOCK_UN); _ = file.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return closeOnError(err)
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return closeOnError(ctx.Err())
		case <-timer.C:
		}
	}
}

func ensureRuntimeDirectory(path string) error {
	if err := ownedDirectory(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	return ownedDirectory(path)
}

func ownedDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("not a real directory")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return errors.New("not owned by current user")
	}
	if info.Mode().Perm()&0o022 != 0 {
		return errors.New("directory is writable by group or others")
	}
	return nil
}

func snapshotPath(path string, info fs.FileInfo) (snapshot, error) {
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return snapshot{}, errors.New("not a regular file")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o022 != 0 {
		return snapshot{}, errors.New("file has unsafe ownership or permissions")
	}
	hash, err := toolchain.SHA256File(path)
	if err != nil {
		return snapshot{}, err
	}
	return snapshot{path: path, mode: info.Mode(), size: info.Size(), hash: hash, dev: uint64(stat.Dev), ino: stat.Ino}, nil
}

func unboundEndpoint(err error) bool {
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}

func acquireBackupLock(context.Context, string) (func(), error) { return func() {}, nil }
func removeProjectLocks(string, bool) error                     { return nil }
func acquireWebUILock(Plan) (func(), error)                     { return func() {}, nil }
func (*Plan) inventoryLockFolder() error                        { return nil }
