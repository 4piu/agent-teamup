// Package settings defines project policy independently of the runtime and
// repositories.
package settings

import (
	"fmt"

	"github.com/4piu/agent-teamup/internal/messagewire"
)

type Settings struct {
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
	FetchIntervalMS       int64 `json:"fetch_interval_ms"`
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

func Defaults() Settings {
	return Settings{
		UsageWarnPercent: 80,
		LogMaxBytes:      10 << 20, LogKeep: 3, BackupKeep: 5, AttachmentsWarnBytes: 5 << 30,
		IdleTimeoutMS: 600000, DormantProbeIntervalMS: 2000, ConnectionTimeoutMS: 90000,
		MaxMessageBytes: 16384, MaxToolResultBytes: 65536, ExcerptBytes: 2048,
		MaxAttachmentBytes: 25 << 20, MaxMessageAttachments: 10,
		NormalDelayMS: 60000, LowDelayMS: 1800000,
		FetchIntervalMS: 30000, LandMessageCount: 10,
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
}

// ranges is the one list of the accepted spans. ValidationErrors checks
// against it and RangeOf publishes it, so what the room shows can never
// disagree with what it accepts. Order is the order problems are reported in.
var ranges = []Range{
	{"usage_warn_percent", 1, 100},
	{"log_max_bytes", 65536, 1 << 30},
	{"log_keep", 1, 100},
	{"backup_keep", 1, 1000},
	{"attachments_warn_bytes", 1 << 20, 1<<53 - 1},
	{"idle_timeout_ms", 10000, 86400000},
	{"dormant_probe_interval_ms", 250, 60000},
	{"connection_timeout_ms", 10000, 600000},
	{"max_message_bytes", 1024, MaxMessageBytesCeiling},
	{"fetch_interval_ms", 1000, 600000},
	{"max_tool_result_bytes", 8192, MaxToolResultBytesCeiling},
	{"excerpt_bytes", 64, 16384},
	{"max_attachment_bytes", 1, MaxAttachmentBytesCeiling},
	{"service_change_rate_per_s", 1, 10000},
	{"service_change_burst", 1, 100000},
	{"event_retention_ms", 3600000, 31536000000},
	{"max_replay_events", 100, 1000000},
	{"idempotency_ttl_ms", 3600000, 31536000000},
	{"normal_delay_ms", 0, 3600000},
	{"land_message_count", 0, 100},
	{"event_batch_window_ms", 0, 2000},
}

// NeverDelay is the low_delay_ms value, outside its range, that means never.
const NeverDelay = -1

// lowDelayRange is the span of low_delay_ms besides NeverDelay.
var lowDelayRange = Range{"low_delay_ms", 0, 86400000}

// RangeOf returns the accepted span of a setting. max_message_attachments
// has no upper bound, so its Max is reported with ok true and unbounded
// false; settings without a span report ok false.
func RangeOf(name string) (r Range, unbounded bool, ok bool) {
	if name == "max_message_attachments" {
		return Range{name, 1, 0}, true, true
	}
	if name == lowDelayRange.Name {
		return lowDelayRange, false, true
	}
	for _, r := range ranges {
		if r.Name == name {
			return r, false, true
		}
	}
	return Range{}, false, false
}

func (s Settings) rangedValues() map[string]int64 {
	return map[string]int64{
		"usage_warn_percent": s.UsageWarnPercent, "log_max_bytes": s.LogMaxBytes, "log_keep": s.LogKeep,
		"backup_keep": s.BackupKeep, "attachments_warn_bytes": s.AttachmentsWarnBytes,
		"idle_timeout_ms": s.IdleTimeoutMS, "dormant_probe_interval_ms": s.DormantProbeIntervalMS,
		"connection_timeout_ms": s.ConnectionTimeoutMS, "max_message_bytes": s.MaxMessageBytes,
		"fetch_interval_ms": s.FetchIntervalMS, "max_tool_result_bytes": s.MaxToolResultBytes,
		"excerpt_bytes": s.ExcerptBytes, "max_attachment_bytes": s.MaxAttachmentBytes,
		"service_change_rate_per_s": s.ServiceChangeRatePerS, "service_change_burst": s.ServiceChangeBurst,
		"event_retention_ms": s.EventRetentionMS, "max_replay_events": s.MaxReplayEvents,
		"idempotency_ttl_ms": s.IdempotencyTTLMS, "normal_delay_ms": s.NormalDelayMS,
		"land_message_count": s.LandMessageCount, "event_batch_window_ms": s.EventBatchWindowMS,
	}
}

// ValidationErrors reports every range problem, then checks cross-field rules
// only when the individual values are valid. Validate retains its first-error
// interface; configuration files can name every refused key in one pass.
func (s Settings) ValidationErrors() []error {
	var problems []error
	values := s.rangedValues()
	for _, field := range ranges {
		if value := values[field.Name]; value < field.Min || value > field.Max {
			problems = append(problems, fmt.Errorf("%s must be between %d and %d", field.Name, field.Min, field.Max))
		}
	}
	if s.LowDelayMS != NeverDelay && (s.LowDelayMS < lowDelayRange.Min || s.LowDelayMS > lowDelayRange.Max) {
		problems = append(problems, fmt.Errorf("low_delay_ms must be -1 (never) or between 0 and 86400000"))
	}
	if s.MaxMessageAttachments < 1 {
		problems = append(problems, fmt.Errorf("max_message_attachments must be at least 1"))
	}
	if len(problems) > 0 {
		return problems
	}
	if minimum, ok := messagewire.MinimumSendReceiptBytes(s.MaxMessageBytes, s.MaxMessageAttachments); !ok || s.MaxToolResultBytes < minimum {
		problems = append(problems, fmt.Errorf("max_tool_result_bytes must be at least %d to hold one message receipt with max_message_bytes of text and max_message_attachments files; raise it or lower one of the other two", minimum))
	}
	return problems
}
