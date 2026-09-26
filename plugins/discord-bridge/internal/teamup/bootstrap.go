// Package teamup implements the public service wire protocol used by the
// Discord bridge. It intentionally imports no Teamup implementation package.
package teamup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	ProtocolVersion      = 2
	BootstrapFDEnv       = "TEAMUP_BOOTSTRAP_FD"
	MaximumBootstrapSize = 64 << 10
	PluginID             = "teamup.discord-bridge"
)

var (
	projectIDPattern = regexp.MustCompile(`^prj_[0-9a-hjkmnp-tv-z]{26}$`)
	serviceIDPattern = regexp.MustCompile(`^svc_[0-9a-hjkmnp-tv-z]{26}$`)
)

var requiredPermissions = map[string]struct{}{
	"service.publish": {},
	"room.read":       {},
	"events.read":     {},
	"bridge.messages": {},
}

// Bootstrap is the inherited, non-listable service launch context.
type Bootstrap struct {
	ProtocolVersion     int      `json:"protocol_version"`
	ProjectID           string   `json:"project_id"`
	SocketPath          string   `json:"socket_path"`
	PluginID            string   `json:"plugin_id"`
	ServiceID           string   `json:"service_id"`
	Permissions         []string `json:"permissions"`
	ConfigPath          string   `json:"config_path"`
	SessionHandle       string   `json:"session_handle"`
	ExpiresAt           string   `json:"expires_at"`
	HeartbeatIntervalMS int64    `json:"heartbeat_interval_ms"`
}

// ReadBootstrap reads and closes the inherited bootstrap descriptor. The
// environment variable names a descriptor; it is not itself authority.
func ReadBootstrap() (Bootstrap, error) {
	value := os.Getenv(BootstrapFDEnv)
	fd, err := strconv.Atoi(value)
	if err != nil || fd < 3 {
		return Bootstrap{}, fmt.Errorf("%s is missing or invalid", BootstrapFDEnv)
	}
	file := os.NewFile(uintptr(fd), "teamup-bootstrap")
	if file == nil {
		return Bootstrap{}, errors.New("bootstrap descriptor is unavailable")
	}
	defer file.Close()
	document, err := DecodeBootstrap(file)
	_ = os.Unsetenv(BootstrapFDEnv)
	return document, err
}

// DecodeBootstrap strictly decodes one bounded bootstrap document.
func DecodeBootstrap(reader io.Reader) (Bootstrap, error) {
	if reader == nil {
		return Bootstrap{}, errors.New("bootstrap reader is required")
	}
	data, err := io.ReadAll(io.LimitReader(reader, MaximumBootstrapSize+1))
	if err != nil {
		return Bootstrap{}, fmt.Errorf("read bootstrap: %w", err)
	}
	if len(data) == 0 || len(data) > MaximumBootstrapSize {
		return Bootstrap{}, errors.New("bootstrap document is missing or too large")
	}
	if err := rejectDuplicateNames(data); err != nil {
		return Bootstrap{}, fmt.Errorf("decode bootstrap: %w", err)
	}
	var document Bootstrap
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return Bootstrap{}, fmt.Errorf("decode bootstrap: %w", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Bootstrap{}, errors.New("decode bootstrap: trailing JSON data")
	}
	if err := document.Validate(); err != nil {
		return Bootstrap{}, err
	}
	return document, nil
}

// Validate checks the complete bridge bootstrap contract.
func (document Bootstrap) Validate() error {
	if document.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf("unsupported plugin protocol version %d", document.ProtocolVersion)
	}
	if !projectIDPattern.MatchString(document.ProjectID) || !serviceIDPattern.MatchString(document.ServiceID) {
		return errors.New("bootstrap contains invalid project or service identity")
	}
	if document.PluginID != PluginID {
		return fmt.Errorf("unexpected plugin identity %q", document.PluginID)
	}
	if document.SocketPath != fmt.Sprintf("@teamup-v1-u%d-%s", os.Geteuid(), document.ProjectID) {
		return errors.New("bootstrap socket_path is not the bound project abstract address")
	}
	if !canonicalAbsolutePath(document.ConfigPath) {
		return errors.New("bootstrap config_path is not a canonical absolute path")
	}
	if document.SessionHandle == "" || len(document.SessionHandle) > 4096 || strings.IndexByte(document.SessionHandle, 0) >= 0 {
		return errors.New("bootstrap session authority is invalid")
	}
	if document.HeartbeatIntervalMS < 100 || document.HeartbeatIntervalMS > int64((5*time.Minute)/time.Millisecond) {
		return errors.New("bootstrap heartbeat interval is outside the supported bound")
	}
	expires, err := time.Parse(time.RFC3339Nano, document.ExpiresAt)
	if err != nil || expires.IsZero() {
		return errors.New("bootstrap expires_at is invalid")
	}
	seen := make(map[string]struct{}, len(document.Permissions))
	for _, permission := range document.Permissions {
		if _, known := requiredPermissions[permission]; !known {
			return fmt.Errorf("bootstrap grants unexpected permission %q", permission)
		}
		if _, duplicate := seen[permission]; duplicate {
			return fmt.Errorf("bootstrap repeats permission %q", permission)
		}
		seen[permission] = struct{}{}
	}
	for permission := range requiredPermissions {
		if _, present := seen[permission]; !present {
			return fmt.Errorf("bootstrap omits required permission %q", permission)
		}
	}
	return nil
}

func canonicalAbsolutePath(value string) bool {
	return value != "" && filepath.IsAbs(value) && filepath.Clean(value) == value && strings.IndexByte(value, 0) < 0
}

func rejectDuplicateNames(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := scanJSONValue(decoder); err != nil {
		return err
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON data")
	}
	return nil
}

func scanJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, composite := token.(json.Delim)
	if !composite {
		return nil
	}
	switch delimiter {
	case '{':
		seen := map[string]struct{}{}
		for decoder.More() {
			nameToken, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := nameToken.(string)
			if !ok {
				return errors.New("object field name is not a string")
			}
			if _, exists := seen[name]; exists {
				return fmt.Errorf("duplicate field %q", name)
			}
			seen[name] = struct{}{}
			if err := scanJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
	case '[':
		for decoder.More() {
			if err := scanJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
	default:
		return errors.New("invalid JSON delimiter")
	}
	return err
}
