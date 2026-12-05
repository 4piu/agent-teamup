// Package teamup implements the public service protocol used by the session
// manager. The core and manager share local endpoint validation.
package teamup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

const (
	ProtocolVersion = 2
	BootstrapFDEnv  = "TEAMUP_BOOTSTRAP_FD"
	// MaximumBootstrapSize is the ordinary document plus the two
	// configuration sections the room may hand over, each at the room's
	// 256 KiB file cap.
	MaximumBootstrapSize = 64<<10 + 2*(256<<10)
)

var (
	projectIDPattern = regexp.MustCompile(`^prj_[0-9a-hjkmnp-tv-z]{26}$`)
	serviceIDPattern = regexp.MustCompile(`^svc_[0-9a-hjkmnp-tv-z]{26}$`)
)

// The project setting max_message_bytes is configured within this range.
const (
	minimumMessageBytes = 1024
	maximumMessageBytes = 1 << 20
)

// Bootstrap is the inherited, non-listable service launch context.
type Bootstrap struct {
	ProtocolVersion     int    `json:"protocol_version"`
	ProjectID           string `json:"project_id"`
	SocketPath          string `json:"socket_path"`
	PluginID            string `json:"plugin_id"`
	ServiceID           string `json:"service_id"`
	ConfigPath          string `json:"config_path,omitempty"`
	DataPath            string `json:"data_path"`
	SessionHandle       string `json:"session_handle"`
	ExpiresAt           string `json:"expires_at"`
	HeartbeatIntervalMS int64  `json:"heartbeat_interval_ms"`
	// MaxMessageBytes is the project's max_message_bytes: the most text one
	// direct message may carry.
	MaxMessageBytes int64 `json:"max_message_bytes"`
	// Config is the room's configuration revision and the sections this
	// plugin uses: its own file ("plugin") and the worker templates.
	Config *PluginConfig `json:"config,omitempty"`
}

// PluginConfig is the configuration the room hands the plugin. Revision is
// the room's configuration revision; the same value is in config.changed.
type PluginConfig struct {
	Revision string                     `json:"revision"`
	Sections map[string]json.RawMessage `json:"sections"`
	// Sequence is the room's durable event sequence just before this
	// configuration was read: streaming events after it misses no change.
	Sequence int64 `json:"sequence"`
}

// ReadBootstrap reads and closes the inherited bootstrap descriptor selected
// by the environment, and removes that variable from the process. The
// descriptor number itself is not authority.
func ReadBootstrap() (Bootstrap, error) {
	value := os.Getenv(BootstrapFDEnv)
	// Decision: consume the variable here, before parsing, so every path
	// clears it. Serves: harness runtimes copy os.Environ() into managed
	// agents, where a leftover value points Teamup binaries at an unrelated
	// fd 3; the descriptor itself is closed below and never inherited.
	// Alternative: filter each child environment, which every new runtime
	// would have to repeat. Cost: a reader changes process-wide state, so the
	// service calls it once, before building any runtime.
	_ = os.Unsetenv(BootstrapFDEnv)
	fd, err := strconv.Atoi(value)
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
	if document.SocketPath == "" || document.DataPath == "" || document.SessionHandle == "" {
		return errors.New("bootstrap omits socket, data, or session authority")
	}
	if runtime.GOOS == "linux" {
		if document.SocketPath != fmt.Sprintf("@teamup-v1-u%d-%s", os.Geteuid(), document.ProjectID) {
			return errors.New("bootstrap socket_path is not the bound project abstract address")
		}
	} else if err := localruntime.ValidateEndpoint(document.ProjectID, os.Geteuid(), document.SocketPath); err != nil {
		return fmt.Errorf("bootstrap socket_path: %w", err)
	}
	if document.HeartbeatIntervalMS < 100 || document.HeartbeatIntervalMS > int64((5*time.Minute)/time.Millisecond) {
		return errors.New("bootstrap heartbeat interval is outside the supported bound")
	}
	if document.MaxMessageBytes < minimumMessageBytes || document.MaxMessageBytes > maximumMessageBytes {
		return fmt.Errorf("bootstrap message size limit must be %d to %d bytes", minimumMessageBytes, maximumMessageBytes)
	}
	expires, err := time.Parse(time.RFC3339Nano, document.ExpiresAt)
	if err != nil || expires.IsZero() {
		return errors.New("bootstrap expires_at is invalid")
	}
	return nil
}
