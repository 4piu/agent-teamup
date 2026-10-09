// Package chat implements Teamup's durable project-room domain.
package chat

import (
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/internal/activity"
	"io"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
)

var (
	ErrNotFound                 = errors.New("chat resource not found")
	ErrConflict                 = errors.New("chat resource conflict")
	ErrStaleRevision            = errors.New("stale resource revision")
	ErrForbidden                = errors.New("operation is not authorized")
	ErrMemberDismissed          = errors.New("member is dismissed")
	ErrMemberAlreadyOnline      = errors.New("member already has a current session")
	ErrSessionFence             = errors.New("logical session is not the member's current session")
	ErrChannelArchived          = errors.New("channel is archived")
	ErrChannelBusy              = errors.New("channel has unsettled effects")
	ErrChannelDeleted           = errors.New("channel create request refers to a deleted channel")
	ErrChannelCleanupPending    = errors.New("channel deleted locally; bridge cleanup pending")
	ErrGlobalChannel            = errors.New("global channel is fixed")
	ErrInvariant                = errors.New("durable chat invariant violated")
	ErrIdempotencyConflict      = errors.New("idempotency key was reused with a different request")
	ErrAgentOffline             = errors.New("agent recipient is offline")
	ErrCursorBeyondWatermark    = errors.New("cursor exceeds the durable event watermark")
	ErrInvalidRequest           = errors.New("invalid chat request")
	ErrResourceLimit            = errors.New("chat resource limit reached")
	ErrDeliveryAlreadyStarted   = errors.New("delivery is no longer startable")
	ErrDeliveryNotLatest        = errors.New("delivery is not the latest attempt")
	ErrDeliveryNotRedeliverable = errors.New("delivery cannot be redelivered")
	ErrRateLimited              = errors.New("chat command rate limit reached")
	ErrServerStopping           = errors.New("server is stopping")
	ErrBridgeServiceFence       = errors.New("bridge service session is not current")
	ErrManagedDeliveryFenced    = errors.New("managed agent delivery is paused")
	ErrNotEnrolled              = errors.New("agent conversation is not enrolled")
	ErrManagedOwned             = errors.New("agent member is under managed control")
)

type Clock interface {
	Now() time.Time
}

type Config struct {
	Clock           Clock
	RateClock       Clock
	Entropy         io.Reader
	Limits          Limits
	RateLimits      RateLimits
	Live            LiveConfig
	SendWaitTimeout time.Duration
	// Settings is copied and stored inertly until its owning implementation phases.
	// Nil selects project defaults; an explicit set must be fully valid.
	Settings *settings.Settings
	// Gate admits hold creators. Nil admits everything, for tests that build
	// the repository alone.
	Gate *activity.Gate
}

const (
	DefaultMaxPendingDeliveriesPerRecipient   = 128
	DefaultMaxPendingDeliveriesPerProject     = 4096
	DefaultMaxExecutingDeliveriesPerRecipient = 1
	DefaultMaxExecutingDeliveriesPerProject   = 256
	DefaultMaxDeliveriesPerChain              = 16
	maxConfigurableDeliveriesPerChain         = 64
)

// Limits bounds delivery work. Zero fields select defaults; tests may inject
// smaller positive values. Room entities are not subject to lifetime quotas.
type Limits struct {
	MaxPendingDeliveriesPerRecipient   int
	MaxPendingDeliveriesPerProject     int
	MaxExecutingDeliveriesPerRecipient int
	MaxExecutingDeliveriesPerProject   int
	MaxDeliveriesPerChain              int
}

const (
	DefaultCreateActorBurst        = 20
	DefaultCreateActorPerMinute    = 60
	DefaultCreateProjectBurst      = 100
	DefaultCreateProjectPerMinute  = 600
	DefaultCommandAgentBurst       = 64
	DefaultCommandAgentPerMinute   = 600
	DefaultCommandProjectBurst     = 256
	DefaultCommandProjectPerMinute = 4096
)

// RateLimits configures the process-local token buckets shared by message and
// redelivery creates, and by delivery start and finish commands. Zero fields
// select defaults; tests may inject smaller positive values.
type RateLimits struct {
	CreateActorBurst        int
	CreateActorPerMinute    int
	CreateProjectBurst      int
	CreateProjectPerMinute  int
	CommandAgentBurst       int
	CommandAgentPerMinute   int
	CommandProjectBurst     int
	CommandProjectPerMinute int
}

// RateLimitError contains bounded operational retry guidance without exposing
// any private session identity.
type RateLimitError struct {
	Scope      string
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string { return ErrRateLimited.Error() }
func (e *RateLimitError) Unwrap() error { return ErrRateLimited }

const (
	DefaultAgentStatusFreshness = 60 * time.Second
	DefaultAgentEvidenceSkew    = 5 * time.Second
	DefaultMaxAgentStatusBytes  = 4 << 20
	DefaultMaxLiveSubscribers   = 64
	DefaultMaxSessionStreams    = 4
	DefaultMaxLiveBufferEvents  = 256
	DefaultMaxLiveBufferBytes   = 1 << 20
)

// LiveTimer and LiveAfterFunc make freshness scheduling deterministic in
// tests while production uses time.AfterFunc.
type LiveTimer interface {
	Stop() bool
}

type LiveAfterFunc func(time.Duration, func()) LiveTimer

type LiveConfig struct {
	StatusFreshness      time.Duration
	EvidenceFutureSkew   time.Duration
	MaxStatusBytes       int
	MaxSubscribers       int
	MaxStreamsPerSession int
	MaxBufferEvents      int
	MaxBufferBytes       int
	AfterFunc            LiveAfterFunc
}

type MemberKind string

const (
	MemberHuman MemberKind = "human"
	MemberAgent MemberKind = "agent"
)

type MemberStatus string

const (
	MemberActive    MemberStatus = "active"
	MemberDismissed MemberStatus = "dismissed"
)

type AgentProfile string

const (
	ProfileWorker      AgentProfile = "worker"
	ProfileCoordinator AgentProfile = "coordinator"
)

type Member struct {
	ID             string
	Kind           MemberKind
	DisplayName    string
	Description    string
	Membership     MemberStatus
	Status         string
	DeliveryPaused bool
	Reason         *Reason
	ObservedAt     *time.Time
	ControlMode    string
	Revision       int64
	// AuthorityEpoch identifies the member's incarnation of authority. It
	// advances only at dismissal, which is final.
	AuthorityEpoch        int64
	CreatedAt             time.Time
	UpdatedAt             time.Time
	DismissedAt           time.Time
	LastOnlineAt          time.Time
	Online                bool
	Profile               AgentProfile
	ConnectorNamespace    string
	ConnectorSubjectValue string
	CurrentSessionID      string
}

type Channel struct {
	ID          string
	Name        string
	Description string
	Global      bool
	Status      string
	Revision    int64
	CreatedAt   time.Time
	UpdatedAt   time.Time
	ArchivedAt  time.Time
}

type Instruction struct {
	ChannelID      string
	Text           string
	Revision       int64
	AuthorRole     session.Role
	AuthorMemberID string
	UpdatedAt      time.Time
}

// Actor is derived from an authenticated in-memory session snapshot. Durable
// authorization still validates its session row and, for agents, current fence.
type Actor struct {
	Role      session.Role
	SessionID string
	MemberID  string
	ServiceID string
}

func ActorFromSession(snapshot session.Session) Actor {
	return Actor{Role: snapshot.Role, SessionID: snapshot.ID, MemberID: snapshot.ActingMemberID}
}

type BootstrapResult struct {
	Human  Member
	Global Channel
}

type AgentSubject struct {
	Namespace string
	Value     string
}

// PinnedMember is the member incarnation a BYOC connector is bound to. A
// reconnect presents it so the server validates exactly that member and epoch
// before issuing any lease.
type PinnedMember struct {
	MemberID       string
	AuthorityEpoch int64
}

type AgentSessionRequest struct {
	ManagedOwner   *ManagedServiceActor
	PinnedMember   *PinnedMember
	Subject        AgentSubject
	DisplayName    string
	Description    string
	AdapterID      string
	AdapterVersion string
}

type AgentAttachment struct {
	Member       Member
	Issued       session.Issued
	ChannelIDs   []string
	Instructions []Instruction
}

type CohortUpdate struct {
	Channel   Channel
	MemberIDs []string
}

type SendMessageRequest struct {
	IdempotencyKey     string
	ChannelID          string
	RecipientIDs       []string
	ContentFormat      string
	ContentText        string
	Priority           string
	ReplyToMessageID   string
	SelectorProvenance json.RawMessage
	CorrelationID      string
}

// BridgeMessageActor is derived from a current service session. SendBridgeMessage
// revalidates every field against durable plugin state in its write transaction.
type BridgeMessageActor struct {
	SessionID          string
	ServerInstanceID   string
	ServiceID          string
	PluginID           string
	EnablementRevision int64
}

// BridgeSource is immutable attribution asserted by an authorized local bridge.
type BridgeSource struct {
	Kind             string `json:"kind"`
	ServiceID        string `json:"service_id"`
	PluginID         string `json:"plugin_id"`
	ExternalSystem   string `json:"external_system"`
	ExternalActorRef string `json:"external_actor_ref"`
}

type Message struct {
	ID                 string
	AcceptedSequence   int64
	SenderMemberID     string
	ChannelID          string
	RecipientIDs       []string
	ContentFormat      string
	ContentText        string
	Priority           string
	ReplyToMessageID   string
	SelectorProvenance json.RawMessage
	CorrelationID      string
	CreatedAt          time.Time
	Source             *BridgeSource
}

// InitialDelivery is the immutable admission result. InitialState describes
// what admission committed; later R4 execution state is intentionally absent.
type InitialDelivery struct {
	ID                string
	CreationSequence  int64
	RecipientMemberID string
	InitialState      string
}

type SendMessageResult struct {
	Message          Message
	Deliveries       []InitialDelivery
	Replayed         bool
	RecipientResults []RecipientResult
}

type DeliveryState string

const (
	DeliveryPending        DeliveryState = "pending"
	DeliveryExecuting      DeliveryState = "executing"
	DeliverySucceeded      DeliveryState = "succeeded"
	DeliveryFailed         DeliveryState = "failed"
	DeliveryOutcomeUnknown DeliveryState = "outcome_unknown"
	DeliveryCancelled      DeliveryState = "cancelled"
)

// Delivery is the public-safe durable delivery view. ExecutingSessionID is
// deliberately absent because logical sessions are private implementation
// state rather than a public resource identifier.
type Delivery struct {
	Priority              string
	Reason                *Reason
	ID                    string
	CreationSequence      int64
	MessageID             string
	RecipientMemberID     string
	PredecessorDeliveryID string
	State                 DeliveryState
	Revision              int64
	CreatedAt             time.Time
	UpdatedAt             time.Time
	StartedAt             time.Time
	TerminalAt            time.Time
	TerminalCode          string
	TerminalSummary       string
	Result                json.RawMessage
}

type DeliveryFilter struct {
	AfterCreationSequence int64
	Limit                 int
	MessageID             string
	RecipientMemberID     string
	State                 DeliveryState
}

type DeliveryPage struct {
	Deliveries                []Delivery
	ThroughCreationSequence   int64
	NextAfterCreationSequence *int64
}

// RedeliveryRequest freezes every instruction needed to create one explicit
// successor. MessageID is an argument to RedeliverDelivery and is included in
// the durable idempotency digest.
type RedeliveryRequest struct {
	Priority              string
	IdempotencyKey        string
	RecipientMemberID     string
	PredecessorDeliveryID string
}

type RedeliveryResult struct {
	Delivery Delivery
	Replayed bool
}

// DeliveryNotLatestError exposes only the bounded public state needed by a
// caller to recover from a lost successor race.
type DeliveryNotLatestError struct {
	LatestID       string
	LatestState    DeliveryState
	LatestRevision int64
}

func (e *DeliveryNotLatestError) Error() string { return ErrDeliveryNotLatest.Error() }
func (e *DeliveryNotLatestError) Unwrap() error { return ErrDeliveryNotLatest }

type MessageFilter struct {
	Priority           string
	AfterSequence      int64
	AfterSequenceSet   bool
	AtOrBeforeSequence *int64
	Limit              int
	CreatedAtOrAfter   time.Time
	CreatedBefore      time.Time
	ChannelID          string
	SenderMemberID     string
	RecipientMemberID  string
	ReplyToMessageID   string
}

type MessagePage struct {
	Messages               []Message
	NextAfterSequence      int64
	NextAtOrBeforeSequence *int64
	HasMore                bool
}

type ChannelCohort struct {
	ChannelID string
	MemberIDs []string
}

// EnabledService is the minimal durable service projection shared in a room
// snapshot. Manifest compatibility and process health remain plugin-status
// concerns rather than chat history.
type EnabledService struct {
	ServiceID string
	PluginID  string
	Revision  int64
}

// DurableSnapshot is one SQLite read-transaction view. Transport layers must
// still project internal member continuity/session fields away.
type DurableSnapshot struct {
	ProjectID       string
	ThroughSequence int64
	Members         []Member
	Channels        []Channel
	Cohorts         []ChannelCohort
	Instructions    []Instruction
	EnabledServices []EnabledService
	InboxCursors    map[string]int64
}

// PublicDurableEvent is the allowlisted, secret-free durable replay envelope.
// The later SSE layer wraps it as a durable.event transport event.
type PublicDurableEvent struct {
	Sequence            int64
	EventType           string
	CommittedAt         time.Time
	ActorRole           string
	ActorMemberID       string
	ActorServiceID      string
	RepresentedMemberID string
	ResourceType        string
	ResourceID          string
	ResourceRevision    *int64
	CorrelationID       string
}

type PublicEventPage struct {
	Events          []PublicDurableEvent
	ThroughSequence int64
	HasMore         bool
}

type AgentStatusRequest struct {
	Status        string        `json:"status"`
	Reason        *Reason       `json:"reason"`
	ObservedAt    *time.Time    `json:"observed_at"`
	NativeSupport NativeSupport `json:"native_support"`
}

type CurrentAgentStatus struct {
	Status        string        `json:"status"`
	Reason        *Reason       `json:"reason"`
	ObservedAt    *time.Time    `json:"observed_at"`
	NativeSupport NativeSupport `json:"native_support"`
	MemberID      string        `json:"member_id"`
	PublishedAt   time.Time     `json:"published_at"`
	FreshUntil    time.Time     `json:"fresh_until"`
}

type LiveMember struct {
	Member      Member              `json:"-"`
	MemberID    string              `json:"-"`
	Online      bool                `json:"-"`
	AgentStatus *CurrentAgentStatus `json:"-"`
}

type LiveRuntime struct {
	State           string `json:"state"`
	IdleGraceActive bool   `json:"idle_grace_active"`
}

type LiveSnapshot struct {
	Members []LiveMember `json:"members"`
	Runtime LiveRuntime  `json:"runtime"`
}

type LiveEvent struct {
	Kind    string       `json:"kind"`
	Member  *LiveMember  `json:"member,omitempty"`
	Runtime *LiveRuntime `json:"runtime,omitempty"`
}
