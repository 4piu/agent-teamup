//go:build !windows

package connectorchat

import (
	"os"
	"path/filepath"
)

// PublishConfigFile publishes the closed and flushed connector config.
func PublishConfigFile(source, path string) error {
	if err := os.Rename(source, path); err != nil {
		return err
	}
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
