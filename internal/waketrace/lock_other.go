//go:build !linux && !darwin

package waketrace

import (
	"errors"
	"os"
)

func lockFile(*os.File) error { return errors.New("wake trace locking unsupported") }
func unlockFile(*os.File)     {}
