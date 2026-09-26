// Package teamup implements the public service protocol used by the session
// manager. It intentionally imports no Teamup implementation package.
package teamup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"time"
)

const (
	ProtocolVersion      = 2
	BootstrapFDEnv       = "TEAMUP_BOOTSTRAP_FD"
	MaximumBootstrapSize = 64 << 10
)

var (
	projectIDPattern = regexp.MustCompile(`^prj_[0-9a-hjkmnp-tv-z]{26}$`)
	serviceIDPattern = regexp.MustCompile(`^svc_[0-9a-hjkmnp-tv-z]{26}$`)
)

// Bootstrap is the inherited, non-listable service launch context.
type Bootstrap struct {
	ProtocolVersion     int      `json:"protocol_version"`
	ProjectID           string   `json:"project_id"`
	SocketPath          string   `json:"socket_path"`
	PluginID            string   `json:"plugin_id"`
	ServiceID           string   `json:"service_id"`
	Permissions         []string `json:"permissions"`
	ConfigPath          string   `json:"config_path,omitempty"`
	SessionHandle       string   `json:"session_handle"`
	ExpiresAt           string   `json:"expires_at"`
	HeartbeatIntervalMS int64    `json:"heartbeat_interval_ms"`
}

// ReadBootstrap reads and closes the inherited bootstrap descriptor selected
// by the environment. The descriptor number itself is not authority.
func ReadBootstrap() (Bootstrap, error) {
	fd, err := strconv.Atoi(os.Getenv(BootstrapFDEnv))
	if err != nil || fd < 3 {
		return Bootstrap{}, fmt.Errorf("%s is missing or invalid", BootstrapFDEnv)
	}
	file := os.NewFile(uintptr(fd), "teamup-bootstrap")
	if file == nil {
		return Bootstrap{}, errors.New("bootstrap descriptor is unavailable")
	}
	defer file.Close()
	return DecodeBootstrap(file)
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
	var document Bootstrap
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return Bootstrap{}, fmt.Errorf("decode bootstrap: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Bootstrap{}, errors.New("decode bootstrap: trailing JSON data")
	}
	if err := document.Validate(); err != nil {
		return Bootstrap{}, err
	}
	return document, nil
}

// Validate verifies the manager's required public bootstrap contract.
func (document Bootstrap) Validate() error {
	if document.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf("unsupported plugin protocol version %d", document.ProtocolVersion)
	}
	if !projectIDPattern.MatchString(document.ProjectID) || !serviceIDPattern.MatchString(document.ServiceID) {
		return errors.New("bootstrap contains invalid project or service identity")
	}
	if document.PluginID != "teamup.session-manager" {
		return fmt.Errorf("unexpected plugin identity %q", document.PluginID)
	}
	if document.SocketPath == "" || document.ConfigPath == "" || document.SessionHandle == "" {
		return errors.New("bootstrap omits socket, config, or session authority")
	}
	if document.SocketPath != fmt.Sprintf("@teamup-v1-u%d-%s", os.Geteuid(), document.ProjectID) {
		return errors.New("bootstrap socket_path is not the bound project abstract address")
	}
	if document.HeartbeatIntervalMS < 100 || document.HeartbeatIntervalMS > int64((5*time.Minute)/time.Millisecond) {
		return errors.New("bootstrap heartbeat interval is outside the supported bound")
	}
	expires, err := time.Parse(time.RFC3339Nano, document.ExpiresAt)
	if err != nil || expires.IsZero() {
		return errors.New("bootstrap expires_at is invalid")
	}
	wanted := map[string]bool{"service.publish": false, "service.commands": false}
	for _, permission := range document.Permissions {
		if _, known := wanted[permission]; !known {
			return fmt.Errorf("bootstrap grants unexpected permission %q", permission)
		}
		if wanted[permission] {
			return fmt.Errorf("bootstrap repeats permission %q", permission)
		}
		wanted[permission] = true
	}
	for permission, present := range wanted {
		if !present {
			return fmt.Errorf("bootstrap omits required permission %q", permission)
		}
	}
	return nil
}
