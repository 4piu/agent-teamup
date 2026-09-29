package localroom

import (
	"errors"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
)

const (
	defaultRequestTimeout   = 10 * time.Second
	defaultHeartbeat        = 20 * time.Second
	maximumRequestTimeout   = 30 * time.Second
	minimumHeartbeat        = time.Second
	maximumHeartbeat        = 5 * time.Minute
	defaultReconnectFloor   = 250 * time.Millisecond
	defaultReconnectCeiling = 5 * time.Second
)

type MethodAdvertisement struct {
	MethodID              string         `json:"method_id"`
	ContractVersion       int64          `json:"contract_version"`
	DisplayLabel          string         `json:"display_label"`
	MaximumArgumentsBytes int64          `json:"maximum_arguments_bytes"`
	ArgumentsSchema       map[string]any `json:"arguments_schema"`
	ResultSchema          map[string]any `json:"result_schema"`
	SuccessBoundary       string         `json:"success_boundary"`
}

type Options struct {
	Profile           connectorchat.Profile
	Subject           string
	ExpectedRoomID    string
	Methods           []MethodAdvertisement
	AvailabilityState string
	WorkState         string
	RequestTimeout    time.Duration
	HeartbeatInterval time.Duration
}

// AgentStatus is connector-observed native availability. Connectors that have
// a structured harness signal may update it without changing their advertised
// delivery contract.
type AgentStatus struct {
	AvailabilityState string
	ReasonCode        string
	Summary           string
	WorkState         string
}

func (status AgentStatus) validate() error {
	if status.AvailabilityState != "available" && status.AvailabilityState != "degraded" && status.AvailabilityState != "unavailable" && status.AvailabilityState != "unknown" {
		return errors.New("invalid local room availability state")
	}
	if status.WorkState != "idle" && status.WorkState != "working" && status.WorkState != "waiting" && status.WorkState != "unknown" {
		return errors.New("invalid local room work state")
	}
	if len(status.ReasonCode) > 64 || len(status.Summary) > 1024 {
		return errors.New("local room availability detail is too large")
	}
	return nil
}

func (options *Options) normalize() error {
	if options.ExpectedRoomID != "" {
		if err := identity.Validate(options.ExpectedRoomID, "prj"); err != nil {
			return errors.New("invalid expected Teamup room ID")
		}
	}
	if _, err := connectorchat.BootstrapBody(options.Profile, options.Subject); err != nil {
		return err
	}
	if options.AvailabilityState == "" {
		options.AvailabilityState = "available"
	}
	if options.WorkState == "" {
		options.WorkState = "unknown"
	}
	if err := (AgentStatus{AvailabilityState: options.AvailabilityState, WorkState: options.WorkState}).validate(); err != nil {
		return err
	}
	if options.Methods == nil {
		return errors.New("local room delivery methods array is required")
	}
	if options.RequestTimeout == 0 {
		options.RequestTimeout = defaultRequestTimeout
	}
	if options.RequestTimeout < time.Second || options.RequestTimeout > maximumRequestTimeout {
		return errors.New("invalid local room request timeout")
	}
	if options.HeartbeatInterval == 0 {
		options.HeartbeatInterval = defaultHeartbeat
	}
	if options.HeartbeatInterval < minimumHeartbeat || options.HeartbeatInterval > maximumHeartbeat {
		return errors.New("invalid local room heartbeat interval")
	}
	for _, method := range options.Methods {
		if method.MethodID == "" || method.ContractVersion < 1 || method.DisplayLabel == "" || method.MaximumArgumentsBytes < 1 ||
			method.ArgumentsSchema == nil || method.SuccessBoundary == "" {
			return errors.New("incomplete local room delivery method")
		}
	}
	return nil
}
