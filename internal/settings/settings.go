// Package settings defines project policy independently of the runtime and
// repositories.
package settings

import (
	"fmt"

	"github.com/4piu/agent-teamup/internal/messagewire"
)

type Settings struct {
	// IdleReminder, IdleNotice and UsageWarning are the room's on/off
	// switches for the idle reminder, the late-reply notice and the usage
	// warning. Applied live.
	IdleReminder bool `json:"idle_reminder"`
	IdleNotice   bool `json:"idle_notice"`
	UsageWarning bool `json:"usage_warning"`
	// UsageWarnPercent is the live threshold for page usage warnings.
	UsageWarnPercent     int64 `json:"usage_warn_percent"`
	LogMaxBytes          int64 `json:"log_max_bytes"`
	LogKeep              int64 `json:"log_keep"`
	BackupKeep           int64 `json:"backup_keep"`
	AttachmentsWarnBytes int64 `json:"attachments_warn_bytes"`
	// IdleTimeoutMS is how long a server with no use stays up. The server
	// reads it when it starts.
	IdleTimeoutMS int64 `json:"idle_timeout_ms"`
	// DormantProbeIntervalMS is how often a dormant connector looks for the
	// server. Connectors read it each time they become dormant.
	DormantProbeIntervalMS int64 `json:"dormant_probe_interval_ms"`
	// ConnectionTimeoutMS is how long a room keeps a silent connection. Clients
	// heartbeat every third of this value.
	ConnectionTimeoutMS int64 `json:"connection_timeout_ms"`
	// MaxMessageBytes bounds one new message's text, in UTF-8 bytes. A send
	// over it fails with an error naming the limit.
	MaxMessageBytes int64 `json:"max_message_bytes"`
	// MaxToolResultBytes bounds every model-facing result; reads page by it
	// and a new message must fit one result as encoded.
	MaxToolResultBytes int64 `json:"max_tool_result_bytes"`
	// MaxAttachmentBytes bounds one attached file. A send over it fails with
	// an error naming the limit.
	MaxAttachmentBytes int64 `json:"max_attachment_bytes"`
	// MaxMessageAttachments bounds how many files one message carries. Its
	// only upper bound is that a new message's receipt must fit
	// max_tool_result_bytes.
	MaxMessageAttachments int64 `json:"max_message_attachments"`
	// ExcerptBytes is the length of a message excerpt: in history by
	// default, and in a notice about a message that was not delivered.
	ExcerptBytes int64 `json:"excerpt_bytes"`
	// NormalDelayMS is how long a normal entry waits before it wakes its
	// recipient, counted from the entry's creation.
	NormalDelayMS int64 `json:"normal_delay_ms"`
	// LowDelayMS is the same wait for a low entry; -1 means a low entry never
	// wakes by itself and only rides along with another wake.
	LowDelayMS int64 `json:"low_delay_ms"`
	// Delivery keys are applied live by each member's connector.
	FetchIntervalMS      int64  `json:"fetch_interval_ms"`
	LimitResume          string `json:"limit_resume"`
	LimitRetryIntervalMS int64  `json:"limit_retry_interval_ms"`
	// IdleReminderAfterMS is how long an idle agent that owes a reply waits
	// before the room reminds it. Applied live.
	IdleReminderAfterMS int64 `json:"idle_reminder_after_ms"`
	// IdleNoticeAfterMS is how long after that reminder the sender is told.
	// Applied live.
	IdleNoticeAfterMS     int64 `json:"idle_notice_after_ms"`
	LandMessageCount      int64 `json:"land_message_count"`
	ServiceChangeRatePerS int64 `json:"service_change_rate_per_s"`
	ServiceChangeBurst    int64 `json:"service_change_burst"`
	EventBatchWindowMS    int64 `json:"event_batch_window_ms"`
	// EventRetentionMS is how long the room keeps its change log; a client
	// away longer reloads its whole view. Applied live, from the next pruning pass.
	EventRetentionMS int64 `json:"event_retention_ms"`
	// MaxReplayEvents is the most changes a reconnecting client catches up on
	// one by one. Applied live, from the next stream start.
	MaxReplayEvents int64 `json:"max_replay_events"`
	// IdempotencyTTLMS is how long a retried request with the same key returns
	// its first result. Applied live, from the next pruning pass.
	IdempotencyTTLMS int64 `json:"idempotency_ttl_ms"`
}

// MaxMessageBytesCeiling is the largest max_message_bytes a configuration
// may set. Admission and request decoding bound work by it before an exact
// replay lookup, so lowering the setting never breaks a valid replay.
const MaxMessageBytesCeiling = 1 << 20

// MaxToolResultBytesCeiling is the largest max_tool_result_bytes a
// configuration may select; transports that carry model-facing results size
// their frames from it.
const MaxToolResultBytesCeiling = 16 << 20

// MaxAttachmentBytesCeiling is the largest max_attachment_bytes: the Web UI
// reads sizes as JavaScript numbers, which are exact only up to 2^53-1.
// Admission streams files, so memory does not bound it.
const MaxAttachmentBytesCeiling = 1<<53 - 1

const (
	LimitResumeAlways           = "always"
	LimitResumeWithMail         = "mail"
	LimitResumeNever            = "never"
	DefaultLimitRetryIntervalMS = 1800000
)

func Defaults() Settings {
	return Settings{
		IdleReminder: true, IdleNotice: true, UsageWarning: true,
		UsageWarnPercent: 80,
		LogMaxBytes:      10 << 20, LogKeep: 3, BackupKeep: 5, AttachmentsWarnBytes: 5 << 30,
		IdleTimeoutMS: 600000, DormantProbeIntervalMS: 2000, ConnectionTimeoutMS: 90000,
		MaxMessageBytes: 16384, MaxToolResultBytes: 65536, ExcerptBytes: 2048,
		MaxAttachmentBytes: 25 << 20, MaxMessageAttachments: 10,
		NormalDelayMS: 60000, LowDelayMS: 1800000,
		FetchIntervalMS: 30000, LandMessageCount: 10,
		LimitResume: LimitResumeAlways, LimitRetryIntervalMS: DefaultLimitRetryIntervalMS,
		IdleReminderAfterMS: 900000, IdleNoticeAfterMS: 300000,
		ServiceChangeRatePerS: 100, ServiceChangeBurst: 500, EventBatchWindowMS: 100,
		EventRetentionMS: 604800000, MaxReplayEvents: 5000, IdempotencyTTLMS: 86400000,
	}
}

// Resolve copies an explicit set or selects defaults. Only nil selects defaults;
// explicit zeroes are errors and cannot silently turn into project policy.
func Resolve(selected *Settings) (Settings, error) {
	value := Defaults()
	if selected != nil {
		value = *selected
	}
	return value, value.Validate()
}

func (s Settings) Validate() error {
	if problems := s.ValidationErrors(); len(problems) > 0 {
		return problems[0]
	}
	return nil
}

// Range is the accepted span of one integer setting, both ends included.
type Range struct {
	Name     string
	Min, Max int64
	// NoMax marks a span with no upper bound; Max is then unused.
	NoMax bool
}

// ranges is the one list of the accepted spans. ValidationErrors checks
// against it and RangeOf publishes it, so what the room shows can never
// disagree with what it accepts. Order is the order problems are reported in.
var ranges = []Range{
	{Name: "usage_warn_percent", Min: 1, Max: 100},
	{Name: "log_max_bytes", Min: 65536, Max: 1 << 30},
	{Name: "log_keep", Min: 1, Max: 100},
	{Name: "backup_keep", Min: 1, Max: 1000},
	{Name: "attachments_warn_bytes", Min: 1 << 20, Max: 1<<53 - 1},
	{Name: "idle_timeout_ms", Min: 10000, Max: 86400000},
	{Name: "dormant_probe_interval_ms", Min: 250, Max: 60000},
	{Name: "connection_timeout_ms", Min: 10000, Max: 600000},
	{Name: "max_message_bytes", Min: 1024, Max: MaxMessageBytesCeiling},
	{Name: "fetch_interval_ms", Min: 1000, Max: 600000},
	{Name: "limit_retry_interval_ms", Min: 60000, Max: 86400000},
	{Name: "max_tool_result_bytes", Min: 8192, Max: MaxToolResultBytesCeiling},
	{Name: "excerpt_bytes", Min: 64, Max: 16384},
	{Name: "max_attachment_bytes", Min: 1, Max: MaxAttachmentBytesCeiling},
	{Name: "service_change_rate_per_s", Min: 1, Max: 10000},
	{Name: "service_change_burst", Min: 1, Max: 100000},
	{Name: "event_retention_ms", Min: 3600000, Max: 31536000000},
	{Name: "max_replay_events", Min: 100, Max: 1000000},
	{Name: "idempotency_ttl_ms", Min: 3600000, Max: 31536000000},
	{Name: "normal_delay_ms", Min: 0, Max: 3600000},
	{Name: "land_message_count", Min: 0, Max: 100},
	{Name: "idle_reminder_after_ms", Min: 60000, Max: 86400000},
	{Name: "idle_notice_after_ms", Min: 60000, Max: 86400000},
	{Name: "event_batch_window_ms", Min: 0, Max: 2000},
}

// NeverDelay is the low_delay_ms value, outside its range, that means never.
const NeverDelay = -1

// lowDelayRange is the span of low_delay_ms besides NeverDelay.
var lowDelayRange = Range{Name: "low_delay_ms", Min: 0, Max: 86400000}

// attachmentsRange is the span of max_message_attachments. Its only upper
// bound is the receipt rule checked after the ranges.
var attachmentsRange = Range{Name: "max_message_attachments", Min: 1, NoMax: true}

// RangeOf returns the accepted span of a setting; ok is false for settings
// without one (booleans, text, the format).
func RangeOf(name string) (r Range, ok bool) {
	switch name {
	case lowDelayRange.Name:
		return lowDelayRange, true
	case attachmentsRange.Name:
		return attachmentsRange, true
	}
	for _, r := range ranges {
		if r.Name == name {
			return r, true
		}
	}
	return Range{}, false
}

func (s Settings) rangedValues() map[string]int64 {
	return map[string]int64{
		"usage_warn_percent": s.UsageWarnPercent, "log_max_bytes": s.LogMaxBytes, "log_keep": s.LogKeep,
		"backup_keep": s.BackupKeep, "attachments_warn_bytes": s.AttachmentsWarnBytes,
		"idle_timeout_ms": s.IdleTimeoutMS, "dormant_probe_interval_ms": s.DormantProbeIntervalMS,
		"connection_timeout_ms": s.ConnectionTimeoutMS, "max_message_bytes": s.MaxMessageBytes,
		"fetch_interval_ms": s.FetchIntervalMS, "max_tool_result_bytes": s.MaxToolResultBytes,
		"limit_retry_interval_ms": s.LimitRetryIntervalMS,
		"excerpt_bytes":           s.ExcerptBytes, "max_attachment_bytes": s.MaxAttachmentBytes,
		"service_change_rate_per_s": s.ServiceChangeRatePerS, "service_change_burst": s.ServiceChangeBurst,
		"event_retention_ms": s.EventRetentionMS, "max_replay_events": s.MaxReplayEvents,
		"idempotency_ttl_ms": s.IdempotencyTTLMS, "normal_delay_ms": s.NormalDelayMS,
		"idle_reminder_after_ms": s.IdleReminderAfterMS, "idle_notice_after_ms": s.IdleNoticeAfterMS,
		"land_message_count": s.LandMessageCount, "event_batch_window_ms": s.EventBatchWindowMS,
	}
}

// ValidationErrors reports every range problem, then checks cross-field rules
// only when the individual values are valid. Validate retains its first-error
// interface; configuration files can name every refused key in one pass.
func (s Settings) ValidationErrors() []error {
	var problems []error
	values := s.rangedValues()
	switch s.LimitResume {
	case LimitResumeAlways, LimitResumeWithMail, LimitResumeNever:
	default:
		problems = append(problems, fmt.Errorf("limit_resume must be always, mail, or never"))
	}
	for _, field := range ranges {
		if value := values[field.Name]; value < field.Min || value > field.Max {
			problems = append(problems, fmt.Errorf("%s must be between %d and %d", field.Name, field.Min, field.Max))
		}
	}
	if s.LowDelayMS != NeverDelay && (s.LowDelayMS < lowDelayRange.Min || s.LowDelayMS > lowDelayRange.Max) {
		problems = append(problems, fmt.Errorf("low_delay_ms must be -1 (never) or between 0 and 86400000"))
	}
	if s.MaxMessageAttachments < attachmentsRange.Min {
		problems = append(problems, fmt.Errorf("%s must be at least %d", attachmentsRange.Name, attachmentsRange.Min))
	}
	if len(problems) > 0 {
		return problems
	}
	if minimum, ok := messagewire.MinimumSendReceiptBytes(s.MaxMessageBytes, s.MaxMessageAttachments); !ok || s.MaxToolResultBytes < minimum {
		problems = append(problems, fmt.Errorf("max_tool_result_bytes must be at least %d to hold one message receipt with max_message_bytes of text and max_message_attachments files; raise it or lower one of the other two", minimum))
	}
	return problems
}
