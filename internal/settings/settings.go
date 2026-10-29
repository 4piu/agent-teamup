// Package settings defines project policy independently of the runtime and
// repositories.
package settings

import (
	"fmt"

	"github.com/4piu/agent-teamup/internal/messagewire"
)

type Settings struct {
	// WakeRetryMinMS and WakeRetryMaxMS bound the delay between automatic wake starts for a worker whose
	// turn failed for a temporary reason: the first delay, and the ceiling it doubles up to. They are not the
	// runtime's process-recovery backoff. Connectors read them each time a delay is computed.
	WakeRetryMinMS int64 `json:"wake_retry_min_ms"`
	WakeRetryMaxMS int64 `json:"wake_retry_max_ms"`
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
	// WakeInboxBytes bounds complete unread content carried by an idle-start
	// wake. Zero disables content wakes; MaxToolResultBytes remains the ceiling.
	WakeInboxBytes int64 `json:"wake_inbox_bytes"`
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
	FetchIntervalMS  int64 `json:"fetch_interval_ms"`
	LandMessageCount int64 `json:"land_message_count"`
	LandMessageBytes int64 `json:"land_message_bytes"`
	LandBatchBytes   int64 `json:"land_batch_bytes"`
	// AmendMS postpones every earlier entry in the batch each time a later
	// entry joins it, at most MaxAmendments times per entry.
	AmendMS               int64 `json:"amend_ms"`
	MaxAmendments         int64 `json:"max_amendments"`
	ServiceChangeRatePerS int64 `json:"service_change_rate_per_s"`
	ServiceChangeBurst    int64 `json:"service_change_burst"`
	EventBatchWindowMS    int64 `json:"event_batch_window_ms"`
	ReplyGraceMS          int64 `json:"reply_grace_ms"`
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
		WakeRetryMinMS: 60000, WakeRetryMaxMS: 900000,
		IdleTimeoutMS: 600000, DormantProbeIntervalMS: 2000, ConnectionTimeoutMS: 90000,
		MaxMessageBytes: 16384, MaxToolResultBytes: 65536, WakeInboxBytes: 8192, ExcerptBytes: 2048,
		MaxAttachmentBytes: 25 << 20, MaxMessageAttachments: 10,
		NormalDelayMS: 60000, LowDelayMS: 1800000, AmendMS: 20000, MaxAmendments: 3,
		FetchIntervalMS: 30000, LandMessageCount: 10, LandMessageBytes: 4096, LandBatchBytes: 49152,
		ServiceChangeRatePerS: 100, ServiceChangeBurst: 500, EventBatchWindowMS: 100,
		ReplyGraceMS: 60000,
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

// ValidationErrors reports every range problem, then checks cross-field rules
// only when the individual values are valid. Validate retains its first-error
// interface; configuration files can name every refused key in one pass.
func (s Settings) ValidationErrors() []error {
	var problems []error
	if s.WakeInboxBytes < 0 {
		problems = append(problems, fmt.Errorf("wake_inbox_bytes must be at least 0"))
	}
	for _, field := range []struct {
		name            string
		value, min, max int64
	}{
		{"wake_retry_min_ms", s.WakeRetryMinMS, 1000, 3600000},
		{"wake_retry_max_ms", s.WakeRetryMaxMS, 60000, 86400000},
		{"idle_timeout_ms", s.IdleTimeoutMS, 10000, 86400000},
		{"dormant_probe_interval_ms", s.DormantProbeIntervalMS, 250, 60000},
		{"connection_timeout_ms", s.ConnectionTimeoutMS, 10000, 600000},
		{"max_message_bytes", s.MaxMessageBytes, 1024, MaxMessageBytesCeiling},
		{"fetch_interval_ms", s.FetchIntervalMS, 1000, 600000},
		{"land_message_bytes", s.LandMessageBytes, 512, s.MaxMessageBytes},
		{"land_batch_bytes", s.LandBatchBytes, s.LandMessageBytes, 262144},
		{"max_tool_result_bytes", s.MaxToolResultBytes, 8192, MaxToolResultBytesCeiling},
		{"excerpt_bytes", s.ExcerptBytes, 64, 16384},
		{"max_attachment_bytes", s.MaxAttachmentBytes, 1, MaxAttachmentBytesCeiling},
		{"service_change_rate_per_s", s.ServiceChangeRatePerS, 1, 10000},
		{"service_change_burst", s.ServiceChangeBurst, 1, 100000},
	} {
		if field.value < field.min || field.value > field.max {
			problems = append(problems, fmt.Errorf("%s must be between %d and %d", field.name, field.min, field.max))
		}
	}
	for _, field := range []struct {
		name            string
		value, min, max int64
	}{
		{"normal_delay_ms", s.NormalDelayMS, 0, 3600000},
		{"land_message_count", s.LandMessageCount, 0, 100},
		{"amend_ms", s.AmendMS, 0, 600000},
		{"max_amendments", s.MaxAmendments, 0, 100},
		{"event_batch_window_ms", s.EventBatchWindowMS, 0, 2000},
		{"reply_grace_ms", s.ReplyGraceMS, 0, 604800000},
	} {
		if field.value < field.min || field.value > field.max {
			problems = append(problems, fmt.Errorf("%s must be between %d and %d", field.name, field.min, field.max))
		}
	}
	if s.LowDelayMS != -1 && (s.LowDelayMS < 0 || s.LowDelayMS > 86400000) {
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
	if s.WakeRetryMinMS > s.WakeRetryMaxMS {
		problems = append(problems, fmt.Errorf("wake_retry_min_ms must not exceed wake_retry_max_ms"))
	}
	return problems
}
