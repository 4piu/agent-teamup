package plugins

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func openManifest(path string) (*os.File, error) {
	return os.Open(path)
}

func checkManifestExecutable(path string) error {
	if !strings.EqualFold(filepath.Ext(path), ".exe") {
		return errors.New("entrypoint is not a Windows executable")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("executable is not a regular file")
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(name, windows.FILE_EXECUTE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if errors.Is(err, os.ErrPermission) {
		return errEntrypointNotExecutable
	}
	if err != nil {
		return &os.PathError{Op: "check executable access", Path: path, Err: err}
	}
	return windows.CloseHandle(handle)
}
