package webui

import "path/filepath"

// Windows locks a byte of a regular file to serialize directory config writes.
const configLockFile = "webui-config.lock"

func lockDirectory(directory string) (func(), error) {
	return lockWebUIFile(filepath.Join(directory, configLockFile), 0)
}
