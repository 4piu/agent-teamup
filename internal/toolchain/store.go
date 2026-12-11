package toolchain

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/project"
)

func write(root string, doc Document, exclusive bool) error {
	if err := validateRoot(root); err != nil {
		return err
	}
	if err := doc.Validate(); err != nil {
		return err
	}
	path := Path(root)
	if info, err := os.Lstat(path); err == nil {
		if err := checkOwnedRegular(path, info); err != nil {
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
	temp, err := project.CreatePrivateTemp(dir, ".toolchain.tmp-")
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
		if err := replacePin(tempPath, path); err != nil {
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
