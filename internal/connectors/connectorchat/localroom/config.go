package localroom

import (
	"context"
	"errors"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
	"time"
)

const (
	defaultRequestTimeout   = 10 * time.Second
	defaultHeartbeat        = 20 * time.Second
	maximumRequestTimeout   = 30 * time.Second
	minimumHeartbeat        = time.Second
	maximumHeartbeat        = 5 * time.Minute
	defaultReconnectFloor   = time.Second
	defaultReconnectCeiling = 30 * time.Second
	// defaultDormantProbeInterval mirrors the core's dormant_probe_interval_ms
	// default.
	defaultDormantProbeInterval = 2 * time.Second
)

type Options struct {
	// ProjectRoot binds discovery and dormant configuration reads to the
	// adapter's project. Empty preserves discovery from the current directory.
	ProjectRoot string
	Profile     connectorchat.Profile
	Subject     string
	// ManagedMemberID verifies the host's launch identity without sending
	// private link credentials or predecessor ownership to the room.
	ManagedMemberID   string
	OnAttached        func(context.Context)
	OnConnection      func(context.Context, bool)
	ManagedContext    *connectorchat.ManagedContext
	PinnedMember      *connectorchat.PinnedMember
	ExpectedRoomID    string
	NativeSupport     connectorchat.NativeSupport
	InitialStatus     AgentStatus
	RequestTimeout    time.Duration
	HeartbeatInterval time.Duration
	// DormantProbeInterval overrides the project's dormant_probe_interval_ms,
	// for tests. Zero reads the project setting each time the room goes
	// dormant.
	DormantProbeInterval time.Duration
}

// AgentStatus retains the time of actual native evidence. Heartbeats do not
// fabricate a newer observation from old work-state information.
type AgentStatus struct {
	Status     string
	Reason     *connectorchat.Reason
	ObservedAt *time.Time
}

// Validate reports whether the status is publishable.
func (status AgentStatus) Validate() error { return status.validate() }

func (status AgentStatus) validate() error {
	switch status.Status {
	case "idle", "busy", "waiting", "unavailable", "unknown":
	default:
		return errors.New("invalid native activity status")
	}
	if (status.Status == "idle" || status.Status == "busy" || status.Status == "waiting") && (status.ObservedAt == nil || status.ObservedAt.IsZero()) {
		return errors.New("idle, busy and waiting require a native observation time")
	}
	if (status.Status == "waiting" || status.Status == "unavailable") && (status.Reason == nil || status.Reason.Code == "" || status.Reason.Summary == "") {
		return errors.New("waiting and unavailable require a specific native reason")
	}
	if status.Reason != nil && (len(status.Reason.Code) > 64 || len(status.Reason.Summary) > 1024) {
		return errors.New("native reason is too large")
	}
	return nil
}
func (options *Options) normalize() error {
	if options.ManagedMemberID != "" && (identity.Validate(options.ManagedMemberID, "mem") != nil || options.ManagedContext != nil) {
		return errors.New("invalid managed launch member")
	}
	if options.PinnedMember != nil {
		pin := *options.PinnedMember
		options.PinnedMember = &pin
	}
	if options.ExpectedRoomID != "" {
		if err := identity.Validate(options.ExpectedRoomID, "prj"); err != nil {
			return errors.New("invalid expected Teamup room ID")
		}
	}
	if _, err := connectorchat.BootstrapBodyWithAuthority(options.Profile, options.Subject, options.ManagedContext, options.PinnedMember); err != nil {
		return err
	}
	if options.InitialStatus.Status == "" {
		options.InitialStatus.Status = "unknown"
	}
	if err := options.InitialStatus.validate(); err != nil {
		return err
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
	return nil
}
