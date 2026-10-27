package webui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	clientBootstrapEnvironment = "TEAMUP_CLIENT_BOOTSTRAP_FD"
	maximumBootstrapBytes      = 64 << 10
	supportedProtocolVersion   = 2
	webUIPluginID              = "teamup.webui"
)

// ClientBootstrap is the complete, credential-free launch document supplied
// by the Teamup CLI. The browser never receives any part of this document.
type ClientBootstrap struct {
	ProtocolVersion int     `json:"protocol_version"`
	ProjectID       string  `json:"project_id"`
	ProjectRoot     string  `json:"project_root"`
	SocketPath      string  `json:"socket_path"`
	PluginID        string  `json:"plugin_id"`
	ConfigPath      *string `json:"config_path"`
	DataPath        string  `json:"data_path"`
}

func ReadClientBootstrap(reader io.Reader) (ClientBootstrap, error) {
	var bootstrap ClientBootstrap
	data, err := io.ReadAll(io.LimitReader(reader, maximumBootstrapBytes+1))
	if err != nil {
		return bootstrap, fmt.Errorf("read client bootstrap: %w", err)
	}
	if len(data) == 0 || len(data) > maximumBootstrapBytes {
		return bootstrap, errors.New("client bootstrap has an invalid size")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&bootstrap); err != nil {
		return bootstrap, errors.New("client bootstrap is not valid JSON")
	}
	if err := requireJSONEOF(decoder); err != nil {
		return bootstrap, errors.New("client bootstrap contains trailing data")
	}
	if bootstrap.ProtocolVersion != supportedProtocolVersion ||
		bootstrap.PluginID != webUIPluginID || !validProjectID(bootstrap.ProjectID) ||
		!canonicalAbsolutePath(bootstrap.ProjectRoot) ||
		!validCoreEndpoint(bootstrap.ProjectID, bootstrap.SocketPath) || bootstrap.ConfigPath == nil ||
		bootstrap.DataPath != filepath.Join(bootstrap.ProjectRoot, ".teamup", "data", "plugins", webUIPluginID) ||
		*bootstrap.ConfigPath != bootstrap.DataPath {
		return bootstrap, errors.New("client bootstrap contains unsupported or invalid fields")
	}
	resolvedRoot, err := filepath.EvalSymlinks(bootstrap.ProjectRoot)
	if err != nil || resolvedRoot != bootstrap.ProjectRoot {
		return bootstrap, errors.New("client bootstrap project root is not canonical")
	}
	if info, err := os.Lstat(*bootstrap.ConfigPath); err == nil {
		if !info.IsDir() {
			return bootstrap, errors.New("client bootstrap config path is not a directory")
		}
		resolvedConfig, resolveErr := filepath.EvalSymlinks(*bootstrap.ConfigPath)
		if resolveErr != nil || resolvedConfig != *bootstrap.ConfigPath {
			return bootstrap, errors.New("client bootstrap config directory contains a symlink")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return bootstrap, errors.New("client bootstrap config directory cannot be inspected")
	}
	return bootstrap, nil
}

func canonicalAbsolutePath(value string) bool {
	return value != "" && !strings.ContainsRune(value, 0) && filepath.IsAbs(value) && filepath.Clean(value) == value
}

func validCoreEndpoint(projectID, address string) bool {
	return validProjectID(projectID) && address == fmt.Sprintf("@teamup-v1-u%d-%s", os.Geteuid(), projectID)
}

func validProjectID(value string) bool {
	const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"
	if len(value) != len("prj_")+26 || !strings.HasPrefix(value, "prj_") {
		return false
	}
	for _, character := range value[len("prj_"):] {
		if !strings.ContainsRune(alphabet, character) {
			return false
		}
	}
	return strings.ContainsRune("048cgmrw", rune(value[len(value)-1]))
}

func requireJSONEOF(decoder *json.Decoder) error {
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("additional JSON value")
		}
		return err
	}
	return nil
}

func ReadInheritedClientBootstrap() (ClientBootstrap, error) {
	value := os.Getenv(clientBootstrapEnvironment)
	fd, err := strconv.Atoi(value)
	if err != nil || fd < 3 {
		return ClientBootstrap{}, errors.New("client bootstrap descriptor is unavailable")
	}
	file := os.NewFile(uintptr(fd), "teamup-client-bootstrap")
	if file == nil {
		return ClientBootstrap{}, errors.New("client bootstrap descriptor is unavailable")
	}
	defer file.Close()
	bootstrap, err := ReadClientBootstrap(file)
	if err != nil {
		return ClientBootstrap{}, err
	}
	_ = os.Unsetenv(clientBootstrapEnvironment)
	return bootstrap, nil
}
