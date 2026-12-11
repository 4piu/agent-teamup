package worker

import (
	"errors"
	"os"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func prepareHostStore(path string) error {
	file, err := project.OpenStateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.OPEN_ALWAYS)
	if err != nil {
		return errors.New("host store must be a regular file")
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = &os.PathError{Op: "open host store", Path: path, Err: errors.New("must be a regular file")}
	}
	return errors.Join(err, file.Close())
}
