package plugininstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func syncDirectory(string) error { return nil }

func bundleExecutable(path string, info os.FileInfo) bool {
	return info.Mode().IsRegular() && strings.EqualFold(filepath.Ext(path), ".exe")
}
func configExecutable(path string, info os.FileInfo) bool { return bundleExecutable(path, info) }
func endpointCleanupBarrier(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	connection, err := localruntime.DialVerified(ctx, path)
	if err == nil {
		_ = connection.Close()
		return "server endpoint remains bound"
	}
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return ""
	}
	return fmt.Sprintf("server endpoint absence could not be verified: %v", err)
}

func safeRelative(value string) bool {
	return value != "." && filepath.IsLocal(value) && filepath.Clean(value) == value
}

func sealBundleFile(path string, mode os.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

func ensurePrivateDirectory(path string) error { return project.MakePrivateDirectoryIfAbsent(path) }

// removeBundleFiles unlinks each file of a published bundle by name, ignoring
// its read-only mark, so a file the bundle shares with another name keeps the
// attributes that name sees.
func removeBundleFiles(root string) error {
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return err
		}
		handle, err := windows.CreateFile(name, windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			return &os.PathError{Op: "open", Path: path, Err: err}
		}
		defer windows.CloseHandle(handle)
		flags := uint32(windows.FILE_DISPOSITION_DELETE | windows.FILE_DISPOSITION_POSIX_SEMANTICS | windows.FILE_DISPOSITION_IGNORE_READONLY_ATTRIBUTE)
		if err := windows.SetFileInformationByHandle(handle, windows.FileDispositionInfoEx, (*byte)(unsafe.Pointer(&flags)), 4); err != nil {
			return &os.PathError{Op: "remove", Path: path, Err: err}
		}
		return nil
	})
}

// openRegularFile opens a file and returns the handle's own description. Only
// a regular file is returned.
func openRegularFile(path string) (*os.File, os.FileInfo, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		if err == nil {
			err = errors.New("not a regular file")
		}
		return nil, nil, err
	}
	return file, info, nil
}
