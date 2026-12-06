//go:build linux || darwin

package localruntime

import (
	"errors"
	"os"
)

func replaceDescriptor(source, destination string) error { return os.Rename(source, destination) }

func syncDescriptorDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := directory.Sync()
	closeErr := directory.Close()
	return errors.Join(syncErr, closeErr)
}
