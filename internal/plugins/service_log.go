package plugins

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// Service diagnostics retain two small files per plugin, not native protocol
// stdout. The budget matches the managed ACP controller's stderr buffer.
const serviceLogBytes = 64 << 10

// IsServiceLogFile recognizes reserved generated filenames for room cleanup.
func IsServiceLogFile(name string) bool {
	name = strings.TrimSuffix(name, ".1")
	id, found := strings.CutSuffix(name, ".stderr.log")
	return found && validateIdentifier(id, MaxPluginIDBytes) == nil
}

type serviceLog struct {
	mu      sync.Mutex
	path    string
	file    *os.File
	size    int64
	secret  string
	pending string
	closed  bool
}

func openServiceLog(root, pluginID, secret string) (*serviceLog, error) {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return nil, err
	}
	state := filepath.Join(root, ".teamup")
	directory := filepath.Join(state, "logs", "plugins")
	for _, path := range []string{state, filepath.Dir(directory), directory} {
		if path != state {
			if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return nil, err
			}
		}
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || !privateLogPath(info) {
			return nil, fmt.Errorf("unsafe service log directory %s", path)
		}
	}
	log := &serviceLog{path: filepath.Join(directory, pluginID+".stderr.log"), secret: secret}
	for _, path := range []string{log.path, log.path + ".1"} {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || !privateLogPath(info) || info.Size() > serviceLogBytes {
			return nil, fmt.Errorf("unsafe or oversized service log file %s", path)
		}
	}
	if err := log.open(); err != nil {
		return nil, err
	}
	return log, nil
}

func privateLogPath(info os.FileInfo) bool {
	owner, ok := info.Sys().(*syscall.Stat_t)
	return ok && owner.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0o077 == 0 && info.Mode()&os.ModeSymlink == 0
}

func (log *serviceLog) open() error {
	file, err := os.OpenFile(log.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !privateLogPath(info) {
		_ = file.Close()
		return errors.Join(err, errors.New("service log is not a private regular file"))
	}
	log.file, log.size = file, info.Size()
	return nil
}

func (log *serviceLog) Write(value []byte) (int, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.closed {
		return 0, os.ErrClosed
	}
	written := 0
	for len(value) != 0 {
		count := min(len(value), serviceLogBytes)
		text := log.pending + string(value[:count])
		log.pending = ""
		if log.secret != "" {
			text = strings.ReplaceAll(text, log.secret, "[redacted]")
			// Hold only a possible token prefix, so split writes never leak it.
			for hold := min(len(text), len(log.secret)-1); hold > 0; hold-- {
				if strings.HasPrefix(log.secret, text[len(text)-hold:]) {
					log.pending, text = text[len(text)-hold:], text[:len(text)-hold]
					break
				}
			}
		}
		if err := log.write(text); err != nil {
			return written, err
		}
		written += count
		value = value[count:]
	}
	return written, nil
}

func (log *serviceLog) write(text string) error {
	for text != "" {
		if log.size == serviceLogBytes {
			if err := log.file.Close(); err != nil {
				return err
			}
			if err := os.Rename(log.path, log.path+".1"); err != nil {
				return err
			}
			if err := log.open(); err != nil {
				return err
			}
		}
		count := min(len(text), serviceLogBytes-int(log.size))
		written, err := log.file.WriteString(text[:count])
		log.size += int64(written)
		if err != nil {
			return err
		}
		text = text[written:]
	}
	return nil
}

func (log *serviceLog) Close() error {
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.closed {
		return nil
	}
	log.closed = true
	// A final incomplete credential prefix is not useful diagnostic text.
	var flushErr error
	if log.pending != "" {
		flushErr = log.write("[redacted]")
		log.pending = ""
	}
	return errors.Join(flushErr, log.file.Close())
}
