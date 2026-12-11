package logrotate

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func openLog(path string) (*os.File, error) {
	return project.OpenStateFile(path, windows.GENERIC_READ|windows.FILE_APPEND_DATA, windows.OPEN_ALWAYS)
}
func lockLog(file *os.File) error   { return localruntime.LockFile(file, true, false) }
func unlockLog(file *os.File) error { return localruntime.UnlockFile(file) }
func redirectStderr(file *os.File) error {
	return windows.SetStdHandle(windows.STD_ERROR_HANDLE, windows.Handle(file.Fd()))
}

const closeLogAfterLine = true

func makeLogDirectory(directory string) error {
	var below []string
	for path := directory; path != filepath.Dir(path); path = filepath.Dir(path) {
		if strings.EqualFold(filepath.Base(path), ".teamup") {
			for i := len(below) - 1; i >= 0; i-- {
				if err := project.MakePrivateDirectoryIfAbsent(below[i]); err != nil {
					return err
				}
			}
			return nil
		}
		below = append(below, path)
	}
	return os.MkdirAll(directory, 0700)
}
