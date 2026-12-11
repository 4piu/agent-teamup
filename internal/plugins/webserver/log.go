package webserver

import (
	"io"
	"os"
	"path/filepath"
	"strings"
)

type LogObservation struct {
	path string
	info os.FileInfo
}

func LogPath(root string) string {
	return filepath.Join(root, ".teamup", "logs", "plugins", "teamup.webui.stderr.log")
}

func ObserveLog(root string) LogObservation {
	path := LogPath(root)
	info, _ := os.Lstat(path)
	return LogObservation{path: path, info: info}
}

// LastLine reads only the tail written after the observation, including a new
// log created by rotation.
func (observation LogObservation) LastLine() string {
	file, err := openStatus(observation.path)
	if err != nil {
		return ""
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	offset := max(info.Size()-(16<<10), 0)
	if observation.info != nil && os.SameFile(observation.info, info) {
		offset = max(offset, observation.info.Size())
	}
	if offset >= info.Size() {
		return ""
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(file, info.Size()-offset))
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(raw))
	if index := strings.LastIndexByte(line, '\n'); index >= 0 {
		line = line[index+1:]
	}
	return strings.TrimSpace(line)
}
