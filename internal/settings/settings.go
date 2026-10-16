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
	OperationQueueCapacity   int64 `json:"operation_queue_capacity"`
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
	// WakeReminderIntervalMS re-wakes a member whose entries stay unread after
	// a wake-up; 0 disables it.
	WakeReminderIntervalMS int64 `json:"wake_reminder_interval_ms"`
	WakeCoalesceMS         int64 `json:"wake_coalesce_ms"`
	LowWakeAfterMS         int64 `json:"low_wake_after_ms"`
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
		RecoveryBackoffMinMS: 5000, RecoveryBackoffMaxMS: 300000,
		OperationQueueCapacity: 8,
		IdleTimeoutMS:          600000, DormantProbeIntervalMS: 2000,
		MaxMessageBytes: 16384, MaxToolResultBytes: 65536, ExcerptBytes: 2048,
		MaxAttachmentBytes: 25 << 20, MaxMessageAttachments: 10,
		WakeReminderIntervalMS: 600000,
		WakeCoalesceMS:         60000, LowWakeAfterMS: 1800000,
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
		{"operation_queue_capacity", s.OperationQueueCapacity, 1, 1000},
		{"idle_timeout_ms", s.IdleTimeoutMS, 10000, 86400000},
		{"dormant_probe_interval_ms", s.DormantProbeIntervalMS, 250, 60000},
		{"max_message_bytes", s.MaxMessageBytes, 1024, MaxMessageBytesCeiling},
		{"max_tool_result_bytes", s.MaxToolResultBytes, 8192, MaxToolResultBytesCeiling},
		{"excerpt_bytes", s.ExcerptBytes, 64, 16384},
		{"max_attachment_bytes", s.MaxAttachmentBytes, 1, MaxAttachmentBytesCeiling},
	} {
		if field.value < field.min || field.value > field.max {
			return fmt.Errorf("%s must be between %d and %d", field.name, field.min, field.max)
		}
	}
	if s.WakeReminderIntervalMS != 0 && (s.WakeReminderIntervalMS < 60000 || s.WakeReminderIntervalMS > 86400000) {
		return fmt.Errorf("wake_reminder_interval_ms must be 0 or between 60000 and 86400000")
	}
	if s.WakeCoalesceMS != 0 && (s.WakeCoalesceMS < 1000 || s.WakeCoalesceMS > 600000) {
		return fmt.Errorf("wake_coalesce_ms must be 0 or between 1000 and 600000")
	}
	if s.LowWakeAfterMS != 0 && (s.LowWakeAfterMS < 60000 || s.LowWakeAfterMS > 86400000) {
		return fmt.Errorf("low_wake_after_ms must be 0 or between 60000 and 86400000")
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
	return nil
}
