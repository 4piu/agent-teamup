package store

import (
	"encoding/json"
	"time"
)

type Binding struct {
	ID, OriginCommandID, ProfileID, AdapterID, AdapterVersion                    string
	SubjectNamespace, NativeLocator, MemberID                                    string
	ProfileSnapshot                                                              json.RawMessage
	Revision                                                                     int64
	BindingState, ConversationState, ControllerState, TurnState, AttachmentState string
	AvailabilityCode                                                             string
	RequestedSettings                                                            Settings
	EffectiveSettings                                                            Settings
	AvailabilityRetryAt                                                          *time.Time
	AvailabilitySummary                                                          string
	ActiveCommandID                                                              string
	PauseState, PauseCommandID, PauseToken                                       string
	PauseFenceExpectedRevision, PauseFenceRevision                               int64
	CreatedAt, UpdatedAt                                                         time.Time
	AvailabilityObservedAt                                                       *time.Time
	LastAcquiredAt, LastReleasedAt, LastOnlineAt, LastFailureAt                  *time.Time
	LastFailure                                                                  *Failure
	ControlOwner                                                                 *ControlOwner
	PendingControlClaim                                                          *ControlClaim
	PendingOwnerRelease                                                          *ControlRelease
	DesiredRunning                                                               bool
	DesiredSourceAcquisitionID, ServiceID                                        string
	RecoveryAttemptConsumed                                                      bool
	EnablementRevision, IntentionalStopCount                                     int64
}

type Journal struct {
	CommandID, InputDigest, Operation, BindingID, Phase, CorrelationKey, Terminal, FailureCode, FailureSummary string
	Origin, SourceAcquisitionID, ServiceID                                                                     string
	TargetRevision, ResultingRevision                                                                          int64
	EnablementRevision, IntentionalStopCount                                                                   int64
	HasServiceContext                                                                                          bool
	Result                                                                                                     json.RawMessage
	ReportPending                                                                                              bool
	CreatedAt, UpdatedAt                                                                                       time.Time
}

type Settings struct {
	Model           *string `json:"model"`
	ReasoningEffort *string `json:"reasoning_effort"`
	Sandbox         *string `json:"sandbox"`
	AccountContext  *string `json:"account_context"`
	ObservedAt      *string `json:"observed_at"`
}

type Availability struct {
	Code       string  `json:"code"`
	ObservedAt *string `json:"observed_at"`
	RetryAt    *string `json:"retry_at"`
	Summary    *string `json:"summary"`
}

type Timestamps struct {
	CreatedAt      string  `json:"created_at"`
	LastAcquiredAt *string `json:"last_acquired_at"`
	LastReleasedAt *string `json:"last_released_at"`
	LastOnlineAt   *string `json:"last_online_at"`
	LastFailureAt  *string `json:"last_failure_at"`
}

type Failure struct {
	Code       string `json:"code"`
	Summary    string `json:"summary"`
	ObservedAt string `json:"observed_at"`
}

type PublicBinding struct {
	BindingID            string       `json:"binding_id"`
	OriginCommandID      string       `json:"origin_command_id"`
	Revision             int64        `json:"revision"`
	BindingState         string       `json:"binding_state"`
	PauseState           string       `json:"pause_state"`
	ProfileID            string       `json:"profile_id"`
	MemberID             *string      `json:"member_id"`
	AdapterID            string       `json:"adapter_id"`
	AdapterVersion       string       `json:"adapter_version"`
	SubjectNamespace     string       `json:"subject_namespace"`
	NativeConversationID *string      `json:"native_conversation_id"`
	RequestedSettings    Settings     `json:"requested_settings"`
	EffectiveSettings    Settings     `json:"effective_settings"`
	ConversationState    string       `json:"conversation_state"`
	ControllerState      string       `json:"controller_state"`
	TurnState            string       `json:"turn_state"`
	AttachmentState      string       `json:"attachment_state"`
	Availability         Availability `json:"availability"`
	Timestamps           Timestamps   `json:"timestamps"`
	LastFailure          *Failure     `json:"last_failure"`
	// Recovery is the failed automatic restart still outstanding for this binding, or nil. Only the list and inspect reads fill it.
	Recovery *Recovery `json:"recovery"`
}

// Recovery is the outcome of the one automatic restart a binding got, while it is still the latest word on the binding.
type Recovery struct {
	// State is "failed" for a definite failure and "uncertain" when the attempt's outcome is unknown.
	State   string `json:"state"`
	Code    string `json:"code"`
	Summary string `json:"summary"`
	At      string `json:"at"`
}

func (b Binding) Projection() PublicBinding {
	var member, ref *string
	if b.MemberID != "" {
		member = &b.MemberID
	}
	if b.NativeLocator != "" {
		v := b.NativeLocator
		ref = &v
	}
	created := b.CreatedAt.Format(time.RFC3339Nano)
	return PublicBinding{BindingID: b.ID, OriginCommandID: b.OriginCommandID, Revision: b.Revision, BindingState: b.BindingState, PauseState: b.PauseState, ProfileID: b.ProfileID, MemberID: member, AdapterID: b.AdapterID, AdapterVersion: b.AdapterVersion, SubjectNamespace: b.SubjectNamespace, NativeConversationID: ref, RequestedSettings: b.RequestedSettings, EffectiveSettings: b.EffectiveSettings, ConversationState: b.ConversationState, ControllerState: b.ControllerState, TurnState: b.TurnState, AttachmentState: b.AttachmentState, Availability: Availability{Code: b.AvailabilityCode, ObservedAt: formatOptionalTime(b.AvailabilityObservedAt), RetryAt: formatOptionalTime(b.AvailabilityRetryAt), Summary: stringPointer(b.AvailabilitySummary)}, Timestamps: Timestamps{CreatedAt: created, LastAcquiredAt: formatOptionalTime(b.LastAcquiredAt), LastReleasedAt: formatOptionalTime(b.LastReleasedAt), LastOnlineAt: formatOptionalTime(b.LastOnlineAt), LastFailureAt: formatOptionalTime(b.LastFailureAt)}, LastFailure: b.LastFailure}
}

func stringPointer(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func formatOptionalTime(v *time.Time) *string {
	if v == nil {
		return nil
	}
	value := v.Format(time.RFC3339Nano)
	return &value
}

type SpawnRequest struct {
	ReservationAttempt                                                             ReservationAttempt
	CommandID, InputDigest, ProfileID, AdapterID, AdapterVersion, SubjectNamespace string
	ReservedBindingID                                                              string
	ProfileSnapshot                                                                json.RawMessage
	ServiceContext                                                                 *ServiceContext
}

// EnrollRequest contains the fully resolved, plugin-private native identity
// and the profile snapshot after its native model, effort, and current account
// context have been adopted. The exact locator is projected only through
// authorized manager operations; it is an identity, not an authentication secret.
type EnrollRequest struct {
	ReservationAttempt                                                             ReservationAttempt
	CommandID, InputDigest, ProfileID, AdapterID, AdapterVersion, SubjectNamespace string
	ReservedBindingID                                                              string
	ProfileSnapshot                                                                json.RawMessage
	NativeLocator                                                                  string
	RequestedSettings                                                              Settings
	ServiceContext                                                                 *ServiceContext
}

type MutationRequest struct {
	// ReleaseIdleObserved is trusted current native evidence, never a caller
	// argument. It permits only an explicitly retried incomplete drain to
	// reserve against its stale turn projection while keeping the same revision.
	ReleaseIdleObserved                          bool
	CommandID, InputDigest, BindingID, Operation string
	Origin, SourceAcquisitionID                  string
	ExpectedRevision                             int64
	TargetSettings                               *Settings
	ServiceContext                               *ServiceContext
}

type ServiceContext struct {
	ServiceID            string
	EnablementRevision   int64
	IntentionalStopCount int64
}

const (
	JournalOriginCoreCommand     = "core_command"
	JournalOriginManagerRecovery = "manager_recovery"
)

type Patch struct {
	BindingState, ConversationState, ControllerState, TurnState, AttachmentState, AvailabilityCode *string
	NativeLocator, MemberID                                                                        *string
	RequestedSettings                                                                              *Settings
	EffectiveSettings                                                                              *Settings
	ClearNativeLocator                                                                             bool
	ClearEffectiveSettings                                                                         bool
	ConfigureControllerAbsent                                                                      bool
	AvailabilityRetryAt                                                                            *string
	AvailabilitySummary                                                                            *string
	Result                                                                                         json.RawMessage
	FailureCode, FailureSummary                                                                    string
	RecoveredControllerAbsent                                                                      bool
	ClearRestartFailure                                                                            *ClearRestartFailure
}

// ClearResult preserves the completed conversation boundary even when its
// optional automatic restart definitely failed. The flattened binding retains
// a claimed conversation for exact resume, or a null identity so core can
// authorize fresh creation from the successful receipt.
type ClearResult struct {
	PublicBinding
	Cleared        bool                 `json:"cleared"`
	RestartFailure *ClearRestartFailure `json:"restart_failure,omitempty"`
}

type ClearRestartFailure struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

type Evidence string

const (
	EvidenceNoEffect Evidence = "definite_no_effect"
	EvidenceSuccess  Evidence = "known_success"
	EvidenceUnknown  Evidence = "unknown"
)

type ControllerAbsenceEvidence string

const EvidenceOwnedProcessAbsent ControllerAbsenceEvidence = "owned_process_absent"
