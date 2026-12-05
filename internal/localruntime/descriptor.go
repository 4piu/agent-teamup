//go:build linux || darwin

package localruntime

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"github.com/4piu/agent-teamup/internal/identity"
)

const (
	DescriptorFormatVersion = 1
	ProtocolVersion         = 2
	maxDescriptorBytes      = 16 * 1024
)

// ErrIncompatibleVersion identifies a well-formed descriptor whose private
// format or runtime protocol cannot be used by this executable.
var ErrIncompatibleVersion = errors.New("incompatible runtime descriptor version")

// RuntimeState is the lifecycle state advertised by a runtime descriptor.
type RuntimeState string

const (
	StateStarting RuntimeState = "starting"
	StateReady    RuntimeState = "ready"
	StateStopping RuntimeState = "stopping"
)

// Descriptor is the strict runtime.json wire document.
type Descriptor struct {
	ProjectRoot       string `json:"project_root"`
	ProjectRootDevice uint64 `json:"project_root_device"`
	ProjectRootInode  uint64 `json:"project_root_inode"`

	FormatVersion     int          `json:"format_version"`
	ProtocolVersion   int          `json:"protocol_version"`
	ProjectID         string       `json:"project_id"`
	PID               int          `json:"pid"`
	ProcessStartTicks uint64       `json:"process_start_ticks"`
	InstanceNonce     string       `json:"instance_nonce"`
	SocketPath        string       `json:"socket_path"`
	State             RuntimeState `json:"state"`
}

// HealthIdentity is the identity tuple a health response must echo.
type HealthIdentity struct {
	ProjectRoot       string `json:"project_root"`
	ProjectRootDevice uint64 `json:"project_root_device"`
	ProjectRootInode  uint64 `json:"project_root_inode"`

	ProtocolVersion int    `json:"protocol_version"`
	ProjectID       string `json:"project_id"`
	InstanceNonce   string `json:"instance_nonce"`
}

// LiveProcessState describes whether a descriptor still names the same
// process. Unknown means process identity could not be inspected.
type LiveProcessState uint8

const (
	LiveProcessUnknown LiveProcessState = iota
	LiveProcessSame
	LiveProcessAbsent
)

// NewInstanceNonce returns a 128-bit lowercase hexadecimal nonce.
func NewInstanceNonce() (string, error) {
	return newInstanceNonceFrom(rand.Reader)
}

func newInstanceNonceFrom(reader io.Reader) (string, error) {
	if reader == nil {
		return "", errors.New("local runtime: nil nonce reader")
	}
	raw := make([]byte, 16)
	if _, err := io.ReadFull(reader, raw); err != nil {
		return "", fmt.Errorf("local runtime: read nonce entropy: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// NewDescriptor constructs a descriptor for the calling process.
func NewDescriptor(projectRoot, projectID, socketPath string, state RuntimeState) (Descriptor, error) {
	ticks, err := ProcessStartTicks(os.Getpid())
	if err != nil {
		return Descriptor{}, err
	}
	nonce, err := NewInstanceNonce()
	if err != nil {
		return Descriptor{}, err
	}
	device, inode, err := RootFileIdentity(projectRoot)
	if err != nil {
		return Descriptor{}, err
	}
	descriptor := Descriptor{
		ProjectRoot: projectRoot, ProjectRootDevice: device, ProjectRootInode: inode,
		FormatVersion:     DescriptorFormatVersion,
		ProtocolVersion:   ProtocolVersion,
		ProjectID:         projectID,
		PID:               os.Getpid(),
		ProcessStartTicks: ticks,
		InstanceNonce:     nonce,
		SocketPath:        socketPath,
		State:             state,
	}
	if err := descriptor.Validate(); err != nil {
		return Descriptor{}, err
	}
	return descriptor, nil
}

// Validate verifies all descriptor fields without probing process liveness.
func (descriptor Descriptor) Validate() error {
	if descriptor.FormatVersion != DescriptorFormatVersion {
		return fmt.Errorf("%w: unsupported format_version %d", ErrIncompatibleVersion, descriptor.FormatVersion)
	}
	if descriptor.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf("%w: unsupported protocol_version %d", ErrIncompatibleVersion, descriptor.ProtocolVersion)
	}
	if err := validateRootName(descriptor.ProjectRoot); err != nil {
		return err
	}
	if err := identity.Validate(descriptor.ProjectID, "prj"); err != nil {
		return fmt.Errorf("project_id: %w", err)
	}
	if descriptor.PID <= 0 || descriptor.ProcessStartTicks == 0 {
		return errors.New("invalid process identity")
	}
	if !validNonce(descriptor.InstanceNonce) {
		return errors.New("invalid instance_nonce")
	}
	if err := ValidateEndpoint(descriptor.ProjectID, os.Geteuid(), descriptor.SocketPath); err != nil {
		return err
	}
	switch descriptor.State {
	case StateStarting, StateReady, StateStopping:
	default:
		return fmt.Errorf("invalid runtime state %q", descriptor.State)
	}
	return nil
}

func validNonce(nonce string) bool {
	if len(nonce) != 32 || strings.ToLower(nonce) != nonce {
		return false
	}
	decoded, err := hex.DecodeString(nonce)
	return err == nil && len(decoded) == 16
}

// ValidateLiveProcess rejects stale descriptors and PID reuse.
func ValidateLiveProcess(descriptor Descriptor) error {
	_, err := InspectLiveProcess(descriptor)
	return err
}

// InspectLiveProcess samples process start ticks once and preserves whether
// that observation proves absence or leaves process identity unknown.
func InspectLiveProcess(descriptor Descriptor) (LiveProcessState, error) {
	return inspectLiveProcessWith(descriptor, ProcessStartTicks)
}

func inspectLiveProcessWith(descriptor Descriptor, readStartTicks func(int) (uint64, error)) (LiveProcessState, error) {
	if err := descriptor.Validate(); err != nil {
		return LiveProcessUnknown, err
	}
	ticks, err := readStartTicks(descriptor.PID)
	if err != nil {
		wrapped := fmt.Errorf("local runtime: stale descriptor: %w", err)
		if errors.Is(err, os.ErrNotExist) {
			return LiveProcessAbsent, wrapped
		}
		return LiveProcessUnknown, wrapped
	}
	if ticks != descriptor.ProcessStartTicks {
		return LiveProcessAbsent, fmt.Errorf("local runtime: stale descriptor: PID start ticks are %d, descriptor has %d", ticks, descriptor.ProcessStartTicks)
	}
	return LiveProcessSame, nil
}

// ValidateHealthIdentity ensures a response belongs to the advertised runtime.
func ValidateHealthIdentity(descriptor Descriptor, health HealthIdentity) error {
	if err := descriptor.Validate(); err != nil {
		return fmt.Errorf("local runtime: invalid descriptor identity: %w", err)
	}
	if health.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf("%w: unsupported health protocol_version %d", ErrIncompatibleVersion, health.ProtocolVersion)
	}
	if health.ProtocolVersion != descriptor.ProtocolVersion ||
		health.ProjectID != descriptor.ProjectID ||
		health.InstanceNonce != descriptor.InstanceNonce ||
		health.ProjectRoot != descriptor.ProjectRoot || health.ProjectRootDevice != descriptor.ProjectRootDevice || health.ProjectRootInode != descriptor.ProjectRootInode {
		return errors.New("local runtime: health identity does not match descriptor")
	}
	return nil
}

// DecodeDescriptor strictly decodes exactly one runtime descriptor.
func DecodeDescriptor(reader io.Reader) (Descriptor, error) {
	if reader == nil {
		return Descriptor{}, errors.New("nil descriptor reader")
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxDescriptorBytes+1))
	if err != nil {
		return Descriptor{}, err
	}
	if len(data) > maxDescriptorBytes {
		return Descriptor{}, errors.New("descriptor exceeds size limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	opening, err := decoder.Token()
	if err != nil {
		return Descriptor{}, fmt.Errorf("decode object: %w", err)
	}
	if delimiter, ok := opening.(json.Delim); !ok || delimiter != '{' {
		return Descriptor{}, errors.New("descriptor must be a JSON object")
	}

	var descriptor Descriptor
	seen := make(map[string]struct{}, 8)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return Descriptor{}, err
		}
		name, ok := token.(string)
		if !ok {
			return Descriptor{}, errors.New("descriptor field name is not a string")
		}
		if _, exists := seen[name]; exists {
			return Descriptor{}, fmt.Errorf("duplicate field %q", name)
		}
		seen[name] = struct{}{}
		switch name {
		case "project_root":
			err = decoder.Decode(&descriptor.ProjectRoot)
		case "project_root_device":
			err = decoder.Decode(&descriptor.ProjectRootDevice)
		case "project_root_inode":
			err = decoder.Decode(&descriptor.ProjectRootInode)
		case "format_version":
			err = decoder.Decode(&descriptor.FormatVersion)
		case "protocol_version":
			err = decoder.Decode(&descriptor.ProtocolVersion)
		case "project_id":
			err = decoder.Decode(&descriptor.ProjectID)
		case "pid":
			err = decoder.Decode(&descriptor.PID)
		case "process_start_ticks":
			err = decoder.Decode(&descriptor.ProcessStartTicks)
		case "instance_nonce":
			err = decoder.Decode(&descriptor.InstanceNonce)
		case "socket_path":
			err = decoder.Decode(&descriptor.SocketPath)
		case "state":
			err = decoder.Decode(&descriptor.State)
		default:
			return Descriptor{}, fmt.Errorf("unknown field %q", name)
		}
		if err != nil {
			return Descriptor{}, fmt.Errorf("decode %s: %w", name, err)
		}
	}
	closing, err := decoder.Token()
	if err != nil {
		return Descriptor{}, err
	}
	if delimiter, ok := closing.(json.Delim); !ok || delimiter != '}' {
		return Descriptor{}, errors.New("descriptor object is not closed")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return Descriptor{}, errors.New("trailing JSON value")
		}
		return Descriptor{}, fmt.Errorf("trailing data: %w", err)
	}
	if descriptor.ProtocolVersion != ProtocolVersion {
		return Descriptor{}, fmt.Errorf("%w: unsupported protocol_version %d", ErrIncompatibleVersion, descriptor.ProtocolVersion)
	}
	for _, required := range []string{"project_root", "project_root_device", "project_root_inode", "format_version", "protocol_version", "project_id", "pid", "process_start_ticks", "instance_nonce", "socket_path", "state"} {
		if _, exists := seen[required]; !exists {
			return Descriptor{}, fmt.Errorf("missing field %q", required)
		}
	}
	if err := descriptor.Validate(); err != nil {
		return Descriptor{}, err
	}
	return descriptor, nil
}

// ReadDescriptor securely reads a regular, owner-private runtime.json.
func ReadDescriptor(path string) (Descriptor, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return Descriptor{}, fmt.Errorf("local runtime: open descriptor %q: %w", path, err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return Descriptor{}, err
	}
	if err := validateDescriptorMetadata(&stat, uint32(os.Geteuid())); err != nil {
		return Descriptor{}, err
	}
	if stat.Size > maxDescriptorBytes {
		return Descriptor{}, errors.New("local runtime: descriptor exceeds size limit")
	}
	descriptor, err := DecodeDescriptor(file)
	if err != nil {
		return Descriptor{}, fmt.Errorf("local runtime: invalid descriptor %q: %w", path, err)
	}
	return descriptor, nil
}

func validateDescriptorMetadata(stat *syscall.Stat_t, euid uint32) error {
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return errors.New("local runtime: descriptor is not a regular file")
	}
	if stat.Uid != euid {
		return errors.New("local runtime: descriptor has wrong owner")
	}
	if stat.Mode&0o077 != 0 {
		return errors.New("local runtime: descriptor has group or other permissions")
	}
	return nil
}
