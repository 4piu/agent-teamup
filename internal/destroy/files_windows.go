package destroy

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func stageStateDirectory(ctx context.Context, source, destination string) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.Now().Add(2 * time.Second)
	timeout := time.NewTimer(time.Until(deadline))
	defer timeout.Stop()
	final := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := localruntime.RenameExclusive(source, destination)
		if err == nil {
			return nil
		}
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return fmt.Errorf("destroy: stage state directory: %w", err)
		}
		if final {
			return ErrStateInUse
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout.C:
			final = true
		case <-ticker.C:
			final = !time.Now().Before(deadline)
		}
	}
}

func unboundEndpoint(err error) bool {
	return errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND)
}

// ownedDirectory keeps the owner check of a folder destroy deletes: a real
// folder, not a link, owned by the current account.
func ownedDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("not a real directory")
	}
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return err
	}
	user, err := project.CurrentUserSID()
	if err != nil {
		return err
	}
	if !owner.Equals(user) && !owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return errors.New("not owned by current user")
	}
	return nil
}
func ensureRuntimeDirectory(path string) error { return project.MakePrivateDirectoryIfAbsent(path) }

func acquireToolchainLock(ctx context.Context, path string) (func(), error) {
	file, err := project.OpenStateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.OPEN_ALWAYS)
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

const webUIServerLock = "webui-server.lock"

var projectLockFiles = []string{
	"backup.lock", "toolchain.lock", "acquisition.lock", "lifecycle.lock",
	webUIServerLock, "webui-config.lock",
}

func acquireWebUILock(plan Plan) (func(), error) {
	directory, err := localruntime.PrepareProjectLocks(plan.Root, plan.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("destroy: project lock directory: %w", err)
	}
	lock, err := localruntime.TryAcquireLifecycleLock(filepath.Join(directory, webUIServerLock))
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return nil, errors.New("destroy: the Web UI is running for this project; stop it before destroying")
	}
	if err != nil {
		return nil, fmt.Errorf("destroy: Web UI lock: %w", err)
	}
	return func() { _ = lock.Release() }, nil
}

func (plan *Plan) inventoryLockFolder() error {
	directory, err := localruntime.ProjectLockDirectory(plan.Root, plan.ProjectID)
	if err != nil {
		return err
	}
	if err := project.CheckPrivatePath(directory, true); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(directory, entry.Name())
		if !slices.ContainsFunc(projectLockFiles, func(name string) bool { return strings.EqualFold(name, entry.Name()) }) {
			plan.RetainedLocks = append(plan.RetainedLocks, path)
			continue
		}
		if err := project.CheckPrivatePath(path, false); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if len(plan.RetainedLocks) > 0 {
		plan.RetainedLocks = append(plan.RetainedLocks, directory)
	}
	return nil
}

func removeProjectLocks(dir string, keepDirectory bool) error {
	if err := project.CheckPrivatePath(dir, true); err != nil {
		return err
	}
	for _, name := range projectLockFiles {
		path := filepath.Join(dir, name)
		if err := project.CheckPrivatePath(path, false); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if keepDirectory {
		return nil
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

func snapshotPath(path string, info fs.FileInfo) (snapshot, error) {
	if !info.Mode().IsRegular() {
		return snapshot{}, errors.New("not a regular file")
	}
	return snapshot{path: path}, nil
}
