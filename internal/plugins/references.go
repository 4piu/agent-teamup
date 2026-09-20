package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const maxReferencedProjectConfigBytes = 1 << 20

type projectConfigReferenceChecker struct {
	projectsDirectory string
}

func (checker projectConfigReferenceChecker) CheckPluginUnreferenced(ctx context.Context, pluginID string) error {
	entries, err := os.ReadDir(checker.projectsDirectory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("scan project plugin references: %w", err)
	}
	for _, entry := range entries {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if !entry.IsDir() {
			if entry.Type()&os.ModeSymlink != 0 {
				return errors.New("unsafe project configuration entry while checking plugin references")
			}
			continue
		}
		configPath := filepath.Join(checker.projectsDirectory, entry.Name(), "config.json")
		referenced, err := projectConfigReferencesPlugin(configPath, pluginID)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
			continue
		}
		if err != nil {
			return fmt.Errorf("check project plugin reference: %w", err)
		}
		if referenced {
			return ErrPluginStillEnabled
		}
	}
	return nil
}

func projectConfigReferencesPlugin(path, pluginID string) (bool, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return false, err
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG || stat.Uid != uint32(os.Geteuid()) || stat.Mode&0o077 != 0 || stat.Size > maxReferencedProjectConfigBytes {
		return false, errors.New("unsafe project config metadata while checking plugin references")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxReferencedProjectConfigBytes+1))
	if err != nil || len(data) > maxReferencedProjectConfigBytes {
		return false, errors.New("invalid project config size while checking plugin references")
	}
	if err := rejectDuplicateNames(data); err != nil {
		return false, fmt.Errorf("invalid project config JSON: %w", err)
	}
	var root map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&root); err != nil || root == nil {
		return false, errors.New("project config must be a JSON object")
	}
	raw, present := root["plugins"]
	if !present {
		return false, nil
	}
	var entries []struct {
		PluginID string `json:"plugin_id"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
		return false, errors.New("project plugins must be an array")
	}
	for _, entry := range entries {
		if err := validateIdentifier(entry.PluginID, MaxPluginIDBytes); err != nil {
			return false, errors.New("project plugin entry has invalid identity")
		}
		if entry.PluginID == pluginID {
			return true, nil
		}
	}
	return false, nil
}
