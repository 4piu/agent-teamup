package worker

import (
	"errors"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func prepareHostStore(path string) error {
	if err := project.CheckPrivatePath(filepath.Dir(path), true); err != nil {
		return err
	}
	file, err := project.OpenPrivatePath(path, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.OPEN_ALWAYS, false)
	if err != nil {
		return errors.New("host store must be a private regular file")
	}
	return file.Close()
}
