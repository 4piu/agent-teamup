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
		info, e := os.Stat(path)
		if e != nil {
			return e
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("host store must be a regular file: %s", path)
		}
		err = nil
	}
	return err
}
