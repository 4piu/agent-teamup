package webserver

import (
	"errors"
	"os"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func serverLockDirectory(root, projectID string) (string, error) {
	return localruntime.ProjectLockDirectory(root, projectID)
}

func lockContention(err error) bool { return errors.Is(err, windows.ERROR_LOCK_VIOLATION) }

func trySharedLock(file *os.File) error {
	if err := localruntime.LockFile(file, false, true); err != nil {
		return err
	}
	return localruntime.UnlockFile(file)
}

func invalidStatusFile(err error) bool {
	var refusal *project.PathAccessRefusal
	return errors.As(err, &refusal)
}

func directoryNotEmpty(err error) bool {
	return errors.Is(err, windows.ERROR_DIR_NOT_EMPTY)
}

func openStatus(path string) (*os.File, error) {
	file, err := project.OpenPrivatePath(path, windows.GENERIC_READ, windows.OPEN_EXISTING, false)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		// A file can deny data reads while allowing its ACL to be inspected.
		if checkErr := project.CheckPrivatePath(path, false); invalidStatusFile(checkErr) {
			return nil, checkErr
		}
	}
	return file, err
}
