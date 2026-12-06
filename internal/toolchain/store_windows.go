package toolchain

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func lock(root string) (func(), error) {
	if err := validateRoot(root); err != nil {
		return nil, err
	}
	binding, err := project.ReadBinding(filepath.Join(root, ".teamup", "project.json"))
	if err != nil {
		return nil, err
	}
	run, err := localruntime.PrepareProjectLocks(root, binding.ProjectID)
	if err != nil {
		return nil, err
	}
	file, err := project.OpenPrivatePath(filepath.Join(run, "toolchain.lock"), windows.GENERIC_READ|windows.GENERIC_WRITE, windows.OPEN_ALWAYS, false)
	if err != nil {
		return nil, err
	}
	if err := localruntime.LockFile(file, true, false); err != nil {
		file.Close()
		return nil, err
	}
	unlock := func() { _ = localruntime.UnlockFile(file); _ = file.Close() }
	current, err := project.ReadBinding(filepath.Join(root, ".teamup", "project.json"))
	if err != nil || current.ProjectID != binding.ProjectID {
		unlock()
		return nil, errors.New("project binding changed while waiting for toolchain lock")
	}
	return unlock, nil
}

func checkOwnedRegular(path string, _ os.FileInfo) error {
	return project.CheckPrivatePath(path, false)
}

func syncDir(string) error { return nil }

func isExecutable(path string, info os.FileInfo) bool {
	return info.Mode().IsRegular() && filepath.Ext(path) == ".exe"
}

func readPin(path string) ([]byte, error) {
	file, err := project.OpenPrivatePath(path, windows.GENERIC_READ, windows.OPEN_EXISTING, false)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, maxDocumentBytes+1))
}

func replacePin(source, target string) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	// A temporary handle opened by another Windows process can prevent an
	// atomic replace even after our readers have enabled FILE_SHARE_DELETE.
	deadline := time.Now().Add(2 * time.Second)
	for {
		err = windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
		if err == nil {
			return nil
		}
		if (!errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED)) || time.Now().After(deadline) {
			return &os.LinkError{Op: "replace toolchain", Old: source, New: target, Err: err}
		}
		time.Sleep(10 * time.Millisecond)
	}
}
