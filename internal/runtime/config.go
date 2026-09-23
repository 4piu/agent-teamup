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

	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/localruntime"
)

const (
	configFormatVersion    = 1
	maxProjectConfigBytes  = 16 << 10
	maxAgentAdapterEntries = 16
)

type projectConfig struct {
	FormatVersion int                              `json:"format_version"`
	OnDemand      bool                             `json:"on_demand"`
	AgentAdapters []httpapi.AgentAdapterPermission `json:"agent_adapters"`
}

// AdapterAuthorizationState is the redacted result of inspecting one exact
// project adapter authorization tuple.
type AdapterAuthorizationState string

const (
	AdapterAuthorized    AdapterAuthorizationState = "authorized"
	AdapterNotAuthorized AdapterAuthorizationState = "not_authorized"
	AdapterAuthUnknown   AdapterAuthorizationState = "unknown"
)

// InspectAgentAdapterAuthorization reads existing project configuration
// without creating runtime directories or starting/contacting a server. Any
// unsafe or malformed configuration is deliberately collapsed to unknown.
func InspectAgentAdapterAuthorization(projectID string, permission httpapi.AgentAdapterPermission) AdapterAuthorizationState {
	path, err := localruntime.ProjectConfigPath(projectID)
	if err != nil {
		return AdapterAuthUnknown
	}
	config, err := readConfig(path)
	if err != nil {
		return AdapterAuthUnknown
	}
	for _, configured := range config.AgentAdapters {
		if configured == permission {
			return AdapterAuthorized
		}
	}
	return AdapterNotAuthorized
}

func readConfig(path string) (projectConfig, error) {
	config := projectConfig{FormatVersion: configFormatVersion, OnDemand: true, AgentAdapters: []httpapi.AgentAdapterPermission{}}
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
	config = projectConfig{}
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
		case "agent_adapters":
			config.AgentAdapters, err = decodeAgentAdapters(decoder)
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
	if config.AgentAdapters == nil {
		config.AgentAdapters = []httpapi.AgentAdapterPermission{}
	}
	if _, err := httpapi.NewAgentBootstrapAllowlist(config.AgentAdapters); err != nil {
		return projectConfig{}, fmt.Errorf("invalid agent adapter allowlist: %w", err)
	}
	return config, nil
}

func decodeAgentAdapters(decoder *json.Decoder) ([]httpapi.AgentAdapterPermission, error) {
	opening, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if delimiter, ok := opening.(json.Delim); !ok || delimiter != '[' {
		return nil, errors.New("agent_adapters must be an array")
	}
	entries := make([]httpapi.AgentAdapterPermission, 0)
	for decoder.More() {
		if len(entries) == maxAgentAdapterEntries {
			return nil, errors.New("too many agent adapter entries")
		}
		entry, err := decodeAgentAdapter(decoder)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	closing, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if delimiter, ok := closing.(json.Delim); !ok || delimiter != ']' {
		return nil, errors.New("invalid agent_adapters array")
	}
	return entries, nil
}

func decodeAgentAdapter(decoder *json.Decoder) (httpapi.AgentAdapterPermission, error) {
	opening, err := decoder.Token()
	if err != nil {
		return httpapi.AgentAdapterPermission{}, err
	}
	if delimiter, ok := opening.(json.Delim); !ok || delimiter != '{' {
		return httpapi.AgentAdapterPermission{}, errors.New("agent adapter entry must be an object")
	}
	entry := httpapi.AgentAdapterPermission{}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return httpapi.AgentAdapterPermission{}, err
		}
		name, ok := token.(string)
		if !ok || seen[name] {
			return httpapi.AgentAdapterPermission{}, errors.New("invalid or duplicate agent adapter field")
		}
		seen[name] = true
		switch name {
		case "adapter_id":
			err = decoder.Decode(&entry.AdapterID)
		case "adapter_version":
			err = decoder.Decode(&entry.AdapterVersion)
		case "subject_namespace":
			err = decoder.Decode(&entry.SubjectNamespace)
		default:
			return httpapi.AgentAdapterPermission{}, fmt.Errorf("unknown agent adapter field %q", name)
		}
		if err != nil {
			return httpapi.AgentAdapterPermission{}, err
		}
	}
	closing, err := decoder.Token()
	if err != nil {
		return httpapi.AgentAdapterPermission{}, err
	}
	if delimiter, ok := closing.(json.Delim); !ok || delimiter != '}' {
		return httpapi.AgentAdapterPermission{}, errors.New("invalid agent adapter object")
	}
	if !seen["adapter_id"] || !seen["adapter_version"] || !seen["subject_namespace"] {
		return httpapi.AgentAdapterPermission{}, errors.New("agent adapter entry is missing required fields")
	}
	return entry, nil
}

func writeConfig(path string, config projectConfig) error {
	if config.FormatVersion != configFormatVersion {
		return errors.New("invalid project config format version")
	}
	if config.AgentAdapters == nil {
		config.AgentAdapters = []httpapi.AgentAdapterPermission{}
	}
	if len(config.AgentAdapters) > maxAgentAdapterEntries {
		return errors.New("too many agent adapter entries")
	}
	if _, err := httpapi.NewAgentBootstrapAllowlist(config.AgentAdapters); err != nil {
		return fmt.Errorf("invalid agent adapter allowlist: %w", err)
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
	projectsDirectory := filepath.Dir(projectDirectory)
	teamupDirectory := filepath.Dir(projectsDirectory)
	if err := os.MkdirAll(filepath.Dir(teamupDirectory), 0o700); err != nil {
		return err
	}
	for _, directory := range []string{teamupDirectory, projectsDirectory, projectDirectory} {
		created := false
		if err := os.Mkdir(directory, 0o700); err == nil {
			created = true
		} else if !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Lstat(directory)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || stat.Uid != uint32(os.Geteuid()) {
			return fmt.Errorf("unsafe private directory %q", directory)
		}
		if created && info.Mode().Perm() != 0o700 {
			if err := os.Chmod(directory, 0o700); err != nil {
				return err
			}
		} else if !created && info.Mode().Perm() != 0o700 {
			return fmt.Errorf("unsafe private directory mode for %q", directory)
		}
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
