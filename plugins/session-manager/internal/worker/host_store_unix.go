//go:build !windows

package worker

import (
	"errors"
	"fmt"
	"os"
)

func prepareHostStore(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		err = f.Close()
	} else if errors.Is(err, os.ErrExist) {
		info, e := os.Lstat(path)
		if e != nil {
			return e
		}
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			return fmt.Errorf("host store must be a mode 0600 regular file: %s", path)
		}
		err = nil
	}
	return err
}
