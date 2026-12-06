package webui

// Windows locks a byte of a regular file to serialize directory config writes.
const configLockFile = "webui-config.lock"

func lockDirectory(_, projectID string) (func(), error) {
	return lockProjectFile(projectID, configLockFile, 0)
}
