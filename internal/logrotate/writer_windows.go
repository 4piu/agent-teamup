package logrotate

import (
	"os"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func private(path string, info os.FileInfo) bool {
	return project.CheckPrivatePath(path, info.IsDir()) == nil
}

func openLog(path string) (*os.File, error) {
	return project.OpenPrivatePath(path, windows.GENERIC_READ|windows.FILE_APPEND_DATA, windows.OPEN_ALWAYS, false)
}
func lockLog(file *os.File) error   { return localruntime.LockFile(file, true, false) }
func unlockLog(file *os.File) error { return localruntime.UnlockFile(file) }
func redirectStderr(file *os.File) error {
	return windows.SetStdHandle(windows.STD_ERROR_HANDLE, windows.Handle(file.Fd()))
}
