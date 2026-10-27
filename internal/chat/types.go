// Package chat implements Teamup's durable project-room domain.
package chat

import (
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/internal/activity"
	"github.com/4piu/agent-teamup/internal/buildinfo"
	"io"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
)

// PriorityRefusal is the server's refusal for a priority outside the
// accepted set. A connector from an older build reaches it with a retired
// value it hard-coded, and passes server errors through to its agent, so
// the text names the reconnect step as well as the accepted values.
const PriorityRefusal = "priority must be urgent, normal or low. If you didn't choose this value, your Teamup connector is from an older build; reconnect its MCP server"

var (
	ErrNotFound              = errors.New("chat resource not found")
	ErrConflict              = errors.New("chat resource conflict")
	ErrStaleRevision         = errors.New("stale resource revision")
	ErrForbidden             = errors.New("operation is not authorized")
	ErrMemberDismissed       = errors.New("member is dismissed")
	ErrMemberAlreadyOnline   = errors.New("member already has a current session")
	ErrSessionFence          = errors.New("logical session is not the member's current session")
	ErrChannelArchived       = errors.New("channel is archived")
	ErrChannelBusy           = errors.New("channel has unsettled effects")
	ErrChannelDeleted        = errors.New("channel create request refers to a deleted channel")
	ErrChannelCleanupPending = errors.New("channel deleted locally; bridge cleanup pending")
	ErrGlobalChannel         = errors.New("global channel is fixed")
	ErrInvariant             = errors.New("durable chat invariant violated")
	ErrIdempotencyConflict   = errors.New("idempotency key was reused with a different request")
	ErrCursorBeyondWatermark = errors.New("cursor exceeds the durable event watermark")
	ErrCursorExpired         = errors.New("cursor is below the retained event floor")
	ErrInvalidRequest        = errors.New("invalid chat request")
	ErrInvalidReplyDeadline  = errors.New("invalid reply deadline")
	ErrResourceLimit         = errors.New("chat resource limit reached")
	ErrRateLimited           = errors.New("chat command rate limit reached")
	ErrServerStopping        = errors.New("server is stopping")
	ErrBridgeServiceFence    = errors.New("bridge service session is not current")
	ErrNotEnrolled           = errors.New("agent conversation is not enrolled")
	ErrManagedOwned          = errors.New("agent member is under managed control")
	ErrInvalidEmoji          = errors.New("emoji is not one fully-qualified emoji of the pinned Unicode version")
	ErrReactionsChanged      = errors.New("the message's reactions changed since the listing began")
)

type Clock interface {
	Now() time.Time
}

type Config struct {
	Clock      Clock
	RateClock  Clock
	Entropy    io.Reader
	RateLimits RateLimits
	Live       LiveConfig
	// Settings seeds the holder when SettingsHolder is nil.
	// Nil selects project defaults; an explicit set must be fully valid.
	Settings *settings.Settings
	// SettingsHolder, when set, is the shared holder a reload updates; it wins over Settings.
	SettingsHolder *settings.Holder
	// Instructions holds instruction bodies, normally the configuration
	// provider. Nil keeps them in memory.
	Instructions InstructionFiles
	// Gate admits hold creators. Nil admits everything, for tests that build
	// the repository alone.
	Gate *activity.Gate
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

type ReplyDeadlineError struct{ Reason string }

func (e *ReplyDeadlineError) Error() string { return ErrInvalidReplyDeadline.Error() + ": " + e.Reason }
func (e *ReplyDeadlineError) Unwrap() error { return ErrInvalidReplyDeadline }

func (e *RateLimitError) Error() string { return ErrRateLimited.Error() }
func (e *RateLimitError) Unwrap() error { return ErrRateLimited }

const (
	DefaultAgentEvidenceSkew   = 5 * time.Second
	DefaultMaxAgentStatusBytes = 4 << 20
	DefaultMaxLiveSubscribers  = 64
	DefaultMaxLiveBufferEvents = 256
	DefaultMaxLiveBufferBytes  = 1 << 20
)

// LiveTimer and LiveAfterFunc make timer scheduling (the mailbox wake
// countdown) deterministic in tests while production uses time.AfterFunc.
type LiveTimer interface {
	Stop() bool
}

type LiveAfterFunc func(time.Duration, func()) LiveTimer

type LiveConfig struct {
	EvidenceFutureSkew time.Duration
	MaxStatusBytes     int
	MaxSubscribers     int
	MaxBufferEvents    int
	MaxBufferBytes     int
	AfterFunc          LiveAfterFunc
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
	ID          string
	Kind        MemberKind
	DisplayName string
	Description string
	// AvatarSeed is empty when absent; the member ID is then the seed.
	AvatarSeed     string
	Membership     MemberStatus
	Presence       string
	Activity       *MemberActivity
	Runtime        json.RawMessage
	DeliveryPaused bool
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
	// ConnectorBuildState is how the current session's connector build
	// relates to this server's: "same", "different" or "unknown". Empty for a
	// human and for an agent that isn't online.
	ConnectorBuildState string
	// HumanStatus is the human's own status; nil for an agent.
	HumanStatus *HumanStatus
	WakeHealth  *WakeHealth
}

type WakeHealth struct {
	State             string    `json:"state"`
	IncidentID        string    `json:"incident_id"`
	Reason            string    `json:"reason"`
	OpenedAt          time.Time `json:"opened_at"`
	UpdatedAt         time.Time `json:"updated_at"`
	OpenedBySessionID string    `json:"opened_by_session_id"`
}

// HumanStatus is what the person says about themselves. It informs the room
// only and is independent of presence.
type HumanStatus struct {
	State     string    `json:"state"`
	Automatic bool      `json:"automatic"`
	UpdatedAt time.Time `json:"updated_at"`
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

// RoomInstructions is the current policy. Revision zero represents an absent
// record, with empty text/author and a zero update time.
type RoomInstructions struct {
	RoomID         string
	Text           string
	Revision       int64
	AuthorRole     string
	AuthorMemberID string
	UpdatedAt      time.Time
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
	// ConnectorBuild is the build an external connector reported at attach;
	// nil for a managed route and for a connector that predates the report.
	ConnectorBuild *buildinfo.Identity
}

type AgentAttachment struct {
	RoomInstructions RoomInstructions
	Member           Member
	Issued           session.Issued
	ChannelIDs       []string
	Instructions     []Instruction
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
	ReplyBy            *string
	ReplyWithinMS      *int64
	AcknowledgeIDs     []string
	SelectorProvenance json.RawMessage
	CorrelationID      string
	// Attachments are the received files, in order. Their metadata is part
	// of the request an idempotency key fixes.
	Attachments []StagedAttachment
	// QuestionBatch, when set, is admitted with the message as its open
	// Q&A batch.
	QuestionBatch *QuestionBatchSpec
	// Mentions annotate spans of ContentText, sorted and non-overlapping;
	// nil or empty when there are none.
	Mentions []MentionSpan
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
	Complete           *bool
	ReplyToMessageID   string
	ReplyBy            *time.Time
	SelectorProvenance json.RawMessage
	CorrelationID      string
	CreatedAt          time.Time
	Source             *BridgeSource
	// ReadState has one item per recipient, in RecipientIDs order. It is nil
	// for a message admitted before read tracking began ("not tracked").
	ReadState []ReadState
	// Attachments are the message's files in send order.
	Attachments []Attachment
	// SearchExcerpt is set only in search results.
	SearchExcerpt *SearchExcerpt
	// Reactions is the first page of the message's emoji summaries.
	Reactions MessageReactions
	// QuestionBatch is the message's Q&A batch, nil when it has none.
	QuestionBatch *QuestionBatchState
	// Mentions are the message's annotations in text order, never nil once
	// loaded.
	Mentions []Mention
}

// SendMessageResult is the admitted message. Its ReadState holds one unread
// entry per recipient at admission; an ordinary replay returns current state.
// A send-plus-ack replay returns its complete original admission receipt.
type SendMessageResult struct {
	Message         Message
	Replayed        bool
	Acknowledgments []AckItem
}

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
	// InvolvingMemberID matches sender, recipient or a direct reply to this
	// member's message. Other filters still apply to the matching message.
	InvolvingMemberID string
	ReplyToMessageID  string
	// MentionsMemberID lists only messages that @-mention this member.
	MentionsMemberID string
	// Viewer is the reading member, for each message's reactions; empty
	// reads them as no one's.
	Viewer string
	// Text is a search query; only matching messages are listed, each with
	// its SearchExcerpt.
	Text string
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
	RoomInstructions RoomInstructions
	ProjectID        string
	ThroughSequence  int64
	Members          []Member
	Channels         []Channel
	Cohorts          []ChannelCohort
	Instructions     []Instruction
	EnabledServices  []EnabledService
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
	TargetServiceID     string
	ServiceGeneration   *int64
	LifecycleState      string
	Tombstone           *bool
}

type PublicEventPage struct {
	Events          []PublicDurableEvent
	ThroughSequence int64
	HasMore         bool
}

type AgentStatusRequest struct {
	Runtime       json.RawMessage `json:"runtime,omitempty"`
	Status        string          `json:"status"`
	Reason        *Reason         `json:"reason"`
	ObservedAt    *time.Time      `json:"observed_at"`
	NativeSupport NativeSupport   `json:"native_support"`
}

// MemberActivity is the last observed activity, independent of presence.
// Historical observations belong to a session that is no longer current.
type MemberActivity struct {
	Status     string     `json:"status"`
	Reason     *Reason    `json:"reason"`
	ObservedAt *time.Time `json:"observed_at"`
	Historical bool       `json:"historical"`
}

type CurrentAgentStatus struct {
	Runtime       json.RawMessage `json:"runtime"`
	Status        string          `json:"status"`
	Reason        *Reason         `json:"reason"`
	ObservedAt    *time.Time      `json:"observed_at"`
	NativeSupport NativeSupport   `json:"native_support"`
	MemberID      string          `json:"member_id"`
	PublishedAt   time.Time       `json:"published_at"`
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
	Kind       string           `json:"kind"`
	Member     *LiveMember      `json:"member,omitempty"`
	Runtime    *LiveRuntime     `json:"runtime,omitempty"`
	Wake       *MailboxWake     `json:"wake,omitempty"`
	Connection *ConnectionEvent `json:"connection,omitempty"`
}

type ConnectionEvent struct {
	Type   string `json:"type"`
	Reason string `json:"reason"`
}

// MailboxWake is the content-free wake-up frame. It is live
// only: it has no durable sequence and goes to one session's streams.
type MailboxWake struct {
	WakeID         string       `json:"wake_id"`
	Type           string       `json:"type"`
	MemberID       string       `json:"member_id"`
	SessionID      string       `json:"session_id"`
	Kind           string       `json:"kind"`
	Reason         string       `json:"reason"`
	UnreadTotal    int64        `json:"unread_total"`
	UnreadPriority int64        `json:"unread_priority"`
	UnreadNotices  int64        `json:"unread_notices"`
	Senders        []SenderHint `json:"senders"`
	PriorityIDs    []string     `json:"priority_ids"`
	More           bool         `json:"more"`
}
