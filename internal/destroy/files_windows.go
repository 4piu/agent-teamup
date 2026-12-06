package destroy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func (plan *Plan) planConnectors() error { return nil }
func (plan Plan) applyConnectors() error { return nil }

func unboundEndpoint(err error) bool {
	return errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND)
}

func ownedDirectory(path string) error         { return project.CheckPrivatePath(path, true) }
func ensureRuntimeDirectory(path string) error { return project.MakePrivateDirectory(path) }

func acquireToolchainLock(ctx context.Context, path string) (func(), error) {
	file, err := project.OpenPrivatePath(path, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.OPEN_ALWAYS, false)
	if err != nil {
		return nil, err
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			file.Close()
			return nil, err
		}
		err := localruntime.LockFile(file, true, true)
		if err == nil {
			return func() { _ = localruntime.UnlockFile(file); _ = file.Close() }, nil
		}
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			file.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}

func acquireBackupLock(ctx context.Context, path string) (func(), error) {
	return acquireToolchainLock(ctx, path)
}

func removeProjectLocks(dir string) error {
	if err := project.CheckPrivatePath(dir, true); err != nil {
		return err
	}
	for _, name := range []string{"backup.lock", "toolchain.lock", "acquisition.lock", "lifecycle.lock"} {
		path := filepath.Join(dir, name)
		if err := project.CheckPrivatePath(path, false); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	// A launcher that was waiting on lifecycle must first close its handle
	// after it sees that the project was deleted.
	for attempt := 0; ; attempt++ {
		err := os.Remove(dir)
		if err == nil || attempt == 99 || !errors.Is(err, windows.ERROR_DIR_NOT_EMPTY) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func snapshotPath(path string, _ fs.FileInfo) (snapshot, error) {
	file, err := project.OpenPrivatePath(path, windows.GENERIC_READ, windows.OPEN_EXISTING, false)
	if err != nil {
		return snapshot{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return snapshot{}, err
	}
	var id windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &id); err != nil {
		return snapshot{}, err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return snapshot{}, err
	}
	return snapshot{path: path, mode: info.Mode(), size: info.Size(), hash: hex.EncodeToString(hash.Sum(nil)), dev: uint64(id.VolumeSerialNumber), ino: uint64(id.FileIndexHigh)<<32 | uint64(id.FileIndexLow)}, nil
}
