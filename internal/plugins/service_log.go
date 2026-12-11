package plugins

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/4piu/agent-teamup/internal/logrotate"
	"github.com/4piu/agent-teamup/internal/project"
)

// Service diagnostics use the shared room rotation policy.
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
	state := filepath.Join(root, ".teamup")
	if err := project.MakePrivateDirectoryIfAbsent(state); err != nil {
		return nil, err
	}
	directory := filepath.Join(state, "logs", "plugins")
	for _, path := range []string{filepath.Dir(directory), directory} {
		if err := project.MakePrivateDirectoryIfAbsent(path); err != nil {
			return nil, fmt.Errorf("prepare service log directory %s: %w", path, err)
		}
	}
	path := filepath.Join(directory, pluginID+".stderr.log")
	// Existing sizes are deliberately accepted; the first write rotates them.
	for _, name := range []string{path, path + ".1"} {
		if info, err := os.Stat(name); err == nil {
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("service log %s must be a regular file; move the current item aside", name)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return &serviceLog{path: path, writer: logrotate.New(path, nil, os.Stderr)}, nil
}
func (log *serviceLog) Write(data []byte) (int, error) { return log.writer.Write(data) }
func (log *serviceLog) Close() error {
	log.mu.Lock()
	defer log.mu.Unlock()
	log.closed = true
	return log.writer.Close()
}
