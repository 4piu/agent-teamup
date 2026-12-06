package localruntime

import (
	"errors"
	"fmt"
	"os"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func ensureSecureDirectory(path string, _ int) error {
	return project.MakePrivateDirectory(path)
}

func validateSecureDirectory(path string, _ int) error {
	file, err := project.OpenPrivatePath(path, 0, windows.OPEN_EXISTING, true)
	if err != nil {
		return err
	}
	return file.Close()
}

func ReadDescriptor(path string) (Descriptor, error) {
	file, err := project.OpenPrivatePath(path, windows.GENERIC_READ, windows.OPEN_EXISTING, false)
	if err != nil {
		return Descriptor{}, fmt.Errorf("local runtime: open descriptor %q: %w", path, err)
	}
	defer file.Close()
	descriptor, err := DecodeDescriptor(file)
	if err != nil {
		return Descriptor{}, fmt.Errorf("local runtime: invalid descriptor %q: %w", path, err)
	}
	return descriptor, nil
}

func RootFileIdentity(root string) (uint64, uint64, error) {
	name, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return 0, 0, err
	}
	handle, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0, 0, err
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return 0, 0, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return 0, 0, errors.New("local runtime: project root is not a directory")
	}
	return uint64(info.VolumeSerialNumber), uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow), nil
}

func RenameExclusive(source, destination string) error {
	return moveFile(source, destination, 0)
}

// replaceDescriptor publishes a flushed descriptor through a write-through rename.
func replaceDescriptor(source, destination string) error {
	return ReplaceFile(source, destination)
}

// ReplaceFile publishes a flushed file through a write-through rename.
func ReplaceFile(source, destination string) error {
	return moveFile(source, destination, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func moveFile(source, destination string, flags uint32) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(from, to, flags); err != nil {
		return &os.LinkError{Op: "rename", Old: source, New: destination, Err: err}
	}
	return nil
}

func syncDescriptorDirectory(string) error { return nil }

const lockOperation = "LockFileEx"

func openStableLock(path string) (*os.File, error) {
	return project.OpenPrivatePath(path, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.OPEN_ALWAYS, false)
}

func lockExclusive(file *os.File) error {
	return LockFile(file, true, true)
}

func lockBusy(err error) bool { return errors.Is(err, windows.ERROR_LOCK_VIOLATION) }

func unlockFile(file *os.File) error {
	return UnlockFile(file)
}

// LockFile locks a stable file for the lifetime of its handle. The byte is
// beyond the contents of the file so Windows does not block ordinary I/O.
func LockFile(file *os.File, exclusive, nonblocking bool) error {
	var flags uint32
	if exclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	if nonblocking {
		flags |= windows.LOCKFILE_FAIL_IMMEDIATELY
	}
	overlap := windows.Overlapped{OffsetHigh: 0x7fffffff}
	if err := windows.LockFileEx(windows.Handle(file.Fd()), flags, 0, 1, 0, &overlap); err != nil {
		return &os.PathError{Op: lockOperation, Path: file.Name(), Err: err}
	}
	return nil
}

func UnlockFile(file *os.File) error {
	overlap := windows.Overlapped{OffsetHigh: 0x7fffffff}
	return windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, &overlap)
}
