package localroom

import (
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
	defaultReconnectFloor   = 250 * time.Millisecond
	defaultReconnectCeiling = 5 * time.Second
	// defaultDormantProbeInterval mirrors the core's dormant_probe_interval_ms
	// default.
	defaultDormantProbeInterval = 2 * time.Second
)

type Options struct {
	// ProjectRoot binds discovery and dormant configuration reads to the
	// adapter's project. Empty preserves discovery from the current directory.
	ProjectRoot       string
	Profile           connectorchat.Profile
	Subject           string
	ManagedContext    *connectorchat.ManagedContext
	PinnedMember      *connectorchat.PinnedMember
	ExpectedRoomID    string
	NativeSupport     connectorchat.NativeSupport
	InitialStatus     AgentStatus
	RequestTimeout    time.Duration
	HeartbeatInterval time.Duration
	// PassiveStartup makes the first attachment passive: it only finds a
	// running server and never starts one. Owners set it for a startup
	// lookup, and managed workers always, because their manager runs inside
	// a running server. Later tool calls keep their own intent.
	PassiveStartup bool
	// BootstrapStoppingRetry preserves adapters that retry a definite
	// pre-issuance server_stopping refusal. It never retries status/snapshot
	// failures or ambiguous transport loss. All setup phases share 20 seconds.
	BootstrapStoppingRetry bool
	// DormantProbeInterval overrides the project's dormant_probe_interval_ms,
	// for tests. Zero reads the project setting each time the room goes
	// dormant.
	DormantProbeInterval time.Duration
}

// AgentStatus retains the time of actual native evidence. Heartbeats do not
// fabricate a newer observation from old work-state information.
type AgentStatus struct {
	Status            string
	Reason            *connectorchat.Reason
	ObservedAt        *time.Time
	WakeLogDiagnostic *WakeLogDiagnostic
}

type WakeLogDiagnostic struct {
	Unavailable bool      `json:"unavailable"`
	ObservedAt  time.Time `json:"observed_at"`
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
