// Package settings defines project policy independently of the runtime and
// repositories. These P0 values are validated and transported, but are not yet
// consumed by jobs, recovery or delivery.
package settings

import (
	"fmt"

	"github.com/4piu/agent-teamup/internal/messagewire"
)

type Settings struct {
	WatchInlineObservationMS int64 `json:"watch_inline_observation_ms"`
	WatchDecisionDeadlineMS  int64 `json:"watch_decision_deadline_ms"`
	JobsRunningPerOwner      int64 `json:"jobs_running_per_owner"`
	JobsRunningPerRoom       int64 `json:"jobs_running_per_room"`
	NoticeBudgetPerOwner     int64 `json:"notice_budget_per_owner"`
	JobRetentionHours        int64 `json:"job_retention_hours"`
	RecoveryBackoffMinMS     int64 `json:"recovery_backoff_min_ms"`
	RecoveryBackoffMaxMS     int64 `json:"recovery_backoff_max_ms"`
	// WakeRetryMinMS and WakeRetryMaxMS bound the delay between automatic wake starts for a worker whose
	// turn failed for a temporary reason: the first delay, and the ceiling it doubles up to. They are not the
	// runtime's process-recovery backoff. Connectors read them each time a delay is computed.
	WakeRetryMinMS         int64 `json:"wake_retry_min_ms"`
	WakeRetryMaxMS         int64 `json:"wake_retry_max_ms"`
	OperationQueueCapacity int64 `json:"operation_queue_capacity"`
	// IdleTimeoutMS is how long a server with no use stays up. The server
	// reads it when it starts.
	IdleTimeoutMS int64 `json:"idle_timeout_ms"`
	// DormantProbeIntervalMS is how often a dormant connector looks for the
	// server. Connectors read it each time they become dormant.
	DormantProbeIntervalMS int64 `json:"dormant_probe_interval_ms"`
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
		WatchInlineObservationMS: 5000, WatchDecisionDeadlineMS: 35000,
		JobsRunningPerOwner: 100, JobsRunningPerRoom: 1000,
		NoticeBudgetPerOwner: 200, JobRetentionHours: 720,
		RecoveryBackoffMinMS: 5000, RecoveryBackoffMaxMS: 300000, WakeRetryMinMS: 60000, WakeRetryMaxMS: 900000,
		OperationQueueCapacity: 8,
		IdleTimeoutMS:          600000, DormantProbeIntervalMS: 2000,
		MaxMessageBytes: 16384, MaxToolResultBytes: 65536, WakeInboxBytes: 8192, ExcerptBytes: 2048,
		MaxAttachmentBytes: 25 << 20, MaxMessageAttachments: 10,
		NormalDelayMS: 60000, LowDelayMS: 1800000, AmendMS: 20000, MaxAmendments: 3,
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
	if s.WakeInboxBytes < 0 {
		return fmt.Errorf("wake_inbox_bytes must be at least 0")
	}
	for _, field := range []struct {
		name            string
		value, min, max int64
	}{
		{"watch_inline_observation_ms", s.WatchInlineObservationMS, 100, 60000},
		{"watch_decision_deadline_ms", s.WatchDecisionDeadlineMS, 1100, 600000},
		{"jobs_running_per_owner", s.JobsRunningPerOwner, 1, 10000},
		{"jobs_running_per_room", s.JobsRunningPerRoom, 1, 100000},
		{"notice_budget_per_owner", s.NoticeBudgetPerOwner, 2, 100000},
		{"job_retention_hours", s.JobRetentionHours, 1, 87600},
		{"recovery_backoff_min_ms", s.RecoveryBackoffMinMS, 100, 3600000},
		{"recovery_backoff_max_ms", s.RecoveryBackoffMaxMS, 100, 3600000},
		{"wake_retry_min_ms", s.WakeRetryMinMS, 1000, 3600000},
		{"wake_retry_max_ms", s.WakeRetryMaxMS, 60000, 86400000},
		{"operation_queue_capacity", s.OperationQueueCapacity, 1, 1000},
		{"idle_timeout_ms", s.IdleTimeoutMS, 10000, 86400000},
		{"dormant_probe_interval_ms", s.DormantProbeIntervalMS, 250, 60000},
		{"max_message_bytes", s.MaxMessageBytes, 1024, MaxMessageBytesCeiling},
		{"max_tool_result_bytes", s.MaxToolResultBytes, 8192, MaxToolResultBytesCeiling},
		{"excerpt_bytes", s.ExcerptBytes, 64, 16384},
		{"max_attachment_bytes", s.MaxAttachmentBytes, 1, MaxAttachmentBytesCeiling},
		{"service_change_rate_per_s", s.ServiceChangeRatePerS, 1, 10000},
		{"service_change_burst", s.ServiceChangeBurst, 1, 100000},
	} {
		if field.value < field.min || field.value > field.max {
			return fmt.Errorf("%s must be between %d and %d", field.name, field.min, field.max)
		}
	}
	for _, field := range []struct {
		name            string
		value, min, max int64
	}{
		{"normal_delay_ms", s.NormalDelayMS, 0, 3600000},
		{"amend_ms", s.AmendMS, 0, 600000},
		{"max_amendments", s.MaxAmendments, 0, 100},
		{"event_batch_window_ms", s.EventBatchWindowMS, 0, 2000},
		{"reply_grace_ms", s.ReplyGraceMS, 0, 604800000},
	} {
		if field.value < field.min || field.value > field.max {
			return fmt.Errorf("%s must be between %d and %d", field.name, field.min, field.max)
		}
	}
	if s.LowDelayMS != -1 && (s.LowDelayMS < 0 || s.LowDelayMS > 86400000) {
		return fmt.Errorf("low_delay_ms must be -1 (never) or between 0 and 86400000")
	}
	if s.WatchDecisionDeadlineMS < s.WatchInlineObservationMS+1000 {
		return fmt.Errorf("watch_decision_deadline_ms must be at least watch_inline_observation_ms + 1000")
	}
	if s.JobsRunningPerRoom < s.JobsRunningPerOwner {
		return fmt.Errorf("jobs_running_per_room must be at least jobs_running_per_owner")
	}
	if s.MaxMessageAttachments < 1 {
		return fmt.Errorf("max_message_attachments must be at least 1")
	}
	if minimum, ok := messagewire.MinimumSendReceiptBytes(s.MaxMessageBytes, s.MaxMessageAttachments); !ok || s.MaxToolResultBytes < minimum {
		return fmt.Errorf("max_tool_result_bytes must be at least %d to hold one message receipt with max_message_bytes of text and max_message_attachments files; raise it or lower one of the other two", minimum)
	}
	if s.RecoveryBackoffMinMS > s.RecoveryBackoffMaxMS {
		return fmt.Errorf("recovery_backoff_min_ms must not exceed recovery_backoff_max_ms")
	}
	if s.WakeRetryMinMS > s.WakeRetryMaxMS {
		return fmt.Errorf("wake_retry_min_ms must not exceed wake_retry_max_ms")
	}
	return nil
}
