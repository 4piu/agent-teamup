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
	if info, err := os.Stat(path); err == nil {
		if err := checkRegular(info); err != nil {
			return fmt.Errorf("toolchain file: %w", err)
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
	return writeAtomic(path, encoded, exclusive)
}

func writeAtomic(path string, encoded []byte, exclusive bool) error {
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

// CommitPluginSelections publishes the source install and its first turn-ons.
func CommitPluginSelections(root string, doc Document, first []string, finalize func() error) error {
	unlock, err := lock(root)
	if err != nil {
		return err
	}
	defer unlock()
	original, err := Read(root)
	creating := errors.Is(err, os.ErrNotExist)
	if err != nil && !creating {
		return err
	}
	restore, err := prepareTurnOns(root, original, doc, first)
	if err == nil {
		err = write(root, doc, creating)
	}
	if err == nil {
		err = finalize()
	}
	if err != nil && restore != nil {
		return errors.Join(err, restore())
	}
	return err
}
