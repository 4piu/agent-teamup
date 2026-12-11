//go:build !windows

package configprovider

import "os"

func ensureRoot(root string) error { return os.MkdirAll(root, 0o700) }

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
