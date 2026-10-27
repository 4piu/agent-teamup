package toolchain

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func lock(root string) (func(), error) {
	if err := validateRoot(root); err != nil {
		return nil, err
	}
	run := filepath.Join(root, ".teamup", "run")
	if err := os.Mkdir(run, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("create toolchain runtime directory: %w", err)
	}
	info, err := os.Lstat(run)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o700 {
		return nil, errors.New("unsafe toolchain runtime directory")
	}
	path := filepath.Join(root, ".teamup", "run", "toolchain.lock")
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open toolchain lock: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	info, err = file.Stat()
	if err == nil {
		err = checkOwnedRegular(info)
	}
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("unsafe toolchain lock: %w", err)
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		file.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(fd, syscall.LOCK_UN); _ = file.Close() }, nil
}

func write(root string, doc Document, exclusive bool) error {
	if err := validateRoot(root); err != nil {
		return err
	}
	if err := doc.Validate(); err != nil {
		return err
	}
	path := Path(root)
	if info, err := os.Lstat(path); err == nil {
		if err := checkOwnedRegular(info); err != nil {
			return fmt.Errorf("unsafe existing toolchain: %w", err)
		}
		if exclusive {
			return os.ErrExist
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	} else if !exclusive {
		return os.ErrNotExist
	}
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	if len(encoded) > maxDocumentBytes {
		return errors.New("toolchain exceeds size limit")
	}
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".toolchain.tmp-")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(encoded); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if exclusive {
		if err := os.Link(tempPath, path); err != nil {
			return err
		}
	} else {
		if err := os.Rename(tempPath, path); err != nil {
			return err
		}
	}
	return syncDir(dir)
}

// Commit publishes one complete transaction document with one atomic rename.
func Commit(root string, doc Document) error {
	unlock, err := lock(root)
	if err != nil {
		return err
	}
	defer unlock()
	_, err = os.Lstat(Path(root))
	return write(root, doc, errors.Is(err, os.ErrNotExist))
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
