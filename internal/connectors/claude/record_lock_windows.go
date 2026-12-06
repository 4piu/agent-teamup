package claude

import (
	"errors"
	"os"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"golang.org/x/sys/windows"
)

func lockSessionRecord(path string, wait bool) (func(), error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_ALWAYS, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), path)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, errors.Join(err, errors.New("Claude session lock must be a regular file"))
	}
	if err := localruntime.LockFile(file, true, !wait); err != nil {
		file.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, nil
		}
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}

func sessionProcessExists(pid int) bool {
	_, err := localruntime.ProcessStartTicks(pid)
	return !errors.Is(err, os.ErrNotExist)
}
