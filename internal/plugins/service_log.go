package plugins

import (
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/logrotate"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// Service diagnostics retain two small files per plugin, not native protocol
// stdout. The budget matches the managed ACP controller's stderr buffer.
const serviceLogBytes = 10 << 20

// IsServiceLogFile recognizes reserved generated filenames for room cleanup.
func IsServiceLogFile(name string) bool {
	if base, ok := logrotate.IsRotation(name); ok {
		name = base
	}
	id, found := strings.CutSuffix(name, ".stderr.log")
	return found && validateIdentifier(id, MaxPluginIDBytes) == nil
}

type serviceLog struct {
	mu     sync.Mutex
	closed bool
	path   string
	writer *logrotate.Writer
}

func openServiceLog(root, pluginID string) (*serviceLog, error) {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return nil, err
	}
	directory := filepath.Join(root, ".teamup", "logs", "plugins")
	for _, path := range []string{filepath.Join(root, ".teamup"), filepath.Dir(directory), directory} {
		if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || !privateLogPath(info) {
			return nil, fmt.Errorf("unsafe service log directory %s", path)
		}
	}
	path := filepath.Join(directory, pluginID+".stderr.log")
	// Existing sizes are deliberately accepted; the first write rotates them.
	for _, name := range []string{path, path + ".1"} {
		if info, err := os.Lstat(name); err == nil {
			if !info.Mode().IsRegular() || !privateLogPath(info) {
				return nil, fmt.Errorf("unsafe service log file %s", name)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return &serviceLog{path: path, writer: logrotate.New(path, nil, os.Stderr)}, nil
}
func privateLogPath(info os.FileInfo) bool {
	owner, ok := info.Sys().(*syscall.Stat_t)
	return ok && owner.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0077 == 0 && info.Mode()&os.ModeSymlink == 0
}
func (log *serviceLog) Write(data []byte) (int, error) { return log.writer.Write(data) }
func (log *serviceLog) Close() error                   { return log.writer.Close() }
