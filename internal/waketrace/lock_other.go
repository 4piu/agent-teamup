//go:build !linux && !darwin

package waketrace

import (
	"errors"
	"os"
)

func lockFile(*os.File) error { return errors.New("wake trace locking unsupported") }
func unlockFile(*os.File)     {}
func openWakeFile(string, int, os.FileMode) (*os.File, error) {
	return nil, errors.New("wake trace locking unsupported")
}
