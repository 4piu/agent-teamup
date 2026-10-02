//go:build linux

// Package runtime implements the project-scoped local Teamup server lifecycle.
package runtime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	configFormatVersion            = 1
	maxProjectConfigBytes          = 16 << 10
	defaultSendWaitTimeoutMS int64 = 20000
)

type projectConfig struct {
	FormatVersion     int   `json:"format_version"`
	OnDemand          bool  `json:"on_demand"`
	SendWaitTimeoutMS int64 `json:"send_wait_timeout_ms"`
}

func readConfig(path string) (projectConfig, error) {
	config := projectConfig{FormatVersion: configFormatVersion, OnDemand: true, SendWaitTimeoutMS: defaultSendWaitTimeoutMS}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ENOENT) {
		return config, nil
	}
	if err != nil {
		return projectConfig{}, fmt.Errorf("open project config: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return projectConfig{}, err
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG || stat.Uid != uint32(os.Geteuid()) || stat.Mode&0o077 != 0 || stat.Size > maxProjectConfigBytes {
		return projectConfig{}, errors.New("unsafe project config metadata")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxProjectConfigBytes+1))
	if err != nil || len(data) > maxProjectConfigBytes {
		return projectConfig{}, errors.New("invalid project config size")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	opening, err := decoder.Token()
	if err != nil {
		return projectConfig{}, err
	}
	if delimiter, ok := opening.(json.Delim); !ok || delimiter != '{' {
		return projectConfig{}, errors.New("project config must be an object")
	}
	seen := map[string]bool{}
	config = projectConfig{SendWaitTimeoutMS: defaultSendWaitTimeoutMS}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return projectConfig{}, err
		}
		name, ok := token.(string)
		if !ok || seen[name] {
			return projectConfig{}, errors.New("invalid or duplicate project config field")
		}
		seen[name] = true
		switch name {
		case "format_version":
			err = decoder.Decode(&config.FormatVersion)
		case "on_demand":
			err = decoder.Decode(&config.OnDemand)
		case "send_wait_timeout_ms":
			var milliseconds *int64
			err = decoder.Decode(&milliseconds)
			if err == nil {
				if milliseconds == nil {
					return projectConfig{}, errors.New("send_wait_timeout_ms must be a positive integer")
				}
				config.SendWaitTimeoutMS = *milliseconds
			}
		default:
			return projectConfig{}, fmt.Errorf("unknown project config field %q", name)
		}
		if err != nil {
			return projectConfig{}, err
		}
	}
	if _, err := decoder.Token(); err != nil {
		return projectConfig{}, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return projectConfig{}, errors.New("trailing project config data")
	}
	if !seen["format_version"] || !seen["on_demand"] || config.FormatVersion != configFormatVersion {
		return projectConfig{}, errors.New("invalid project config version or fields")
	}
	if err := validateSendWaitTimeout(config.SendWaitTimeoutMS); err != nil {
		return projectConfig{}, err
	}
	return config, nil
}

func validateSendWaitTimeout(milliseconds int64) error {
	if milliseconds <= 0 || milliseconds > int64((1<<63-1)/time.Millisecond) {
		return errors.New("send_wait_timeout_ms must be positive and representable as a Go duration")
	}
	return nil
}

func writeConfig(path string, config projectConfig) error {
	if config.FormatVersion != configFormatVersion {
		return errors.New("invalid project config format version")
	}
	if err := validateSendWaitTimeout(config.SendWaitTimeoutMS); err != nil {
		return err
	}
	if err := ensurePrivateTree(filepath.Dir(path)); err != nil {
		return err
	}
	data, err := json.Marshal(config)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > maxProjectConfigBytes {
		return errors.New("project config exceeds maximum size")
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".config.json.tmp-")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func ensurePrivateTree(projectDirectory string) error {
	info, err := os.Lstat(projectDirectory)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm() != 0o700 {
		return fmt.Errorf("unsafe private project directory %q", projectDirectory)
	}
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
