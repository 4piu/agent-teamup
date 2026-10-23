package settings

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// RoomValues is the immutable running-room subset of Settings. Lifecycle-only
// settings are deliberately absent from this wire value.
type RoomValues struct {
	WatchInlineObservationMS int64 `json:"watch_inline_observation_ms"`
	WatchDecisionDeadlineMS  int64 `json:"watch_decision_deadline_ms"`
	JobsRunningPerOwner      int64 `json:"jobs_running_per_owner"`
	JobsRunningPerRoom       int64 `json:"jobs_running_per_room"`
	NoticeBudgetPerOwner     int64 `json:"notice_budget_per_owner"`
	JobRetentionHours        int64 `json:"job_retention_hours"`
	RecoveryBackoffMinMS     int64 `json:"recovery_backoff_min_ms"`
	RecoveryBackoffMaxMS     int64 `json:"recovery_backoff_max_ms"`
	WakeRetryMinMS           int64 `json:"wake_retry_min_ms"`
	WakeRetryMaxMS           int64 `json:"wake_retry_max_ms"`
	OperationQueueCapacity   int64 `json:"operation_queue_capacity"`
	IdleTimeoutMS            int64 `json:"idle_timeout_ms"`
	MaxMessageBytes          int64 `json:"max_message_bytes"`
	MaxToolResultBytes       int64 `json:"max_tool_result_bytes"`
	MaxAttachmentBytes       int64 `json:"max_attachment_bytes"`
	MaxMessageAttachments    int64 `json:"max_message_attachments"`
	ExcerptBytes             int64 `json:"excerpt_bytes"`
	NormalDelayMS            int64 `json:"normal_delay_ms"`
	LowDelayMS               int64 `json:"low_delay_ms"`
	AmendMS                  int64 `json:"amend_ms"`
	MaxAmendments            int64 `json:"max_amendments"`
	ServiceChangeRatePerS    int64 `json:"service_change_rate_per_s"`
	ServiceChangeBurst       int64 `json:"service_change_burst"`
	EventBatchWindowMS       int64 `json:"event_batch_window_ms"`
}

type Snapshot struct {
	Revision string     `json:"revision"`
	Values   RoomValues `json:"values"`
}

func RoomValuesFrom(s Settings) RoomValues {
	return RoomValues{
		s.WatchInlineObservationMS, s.WatchDecisionDeadlineMS, s.JobsRunningPerOwner, s.JobsRunningPerRoom,
		s.NoticeBudgetPerOwner, s.JobRetentionHours, s.RecoveryBackoffMinMS, s.RecoveryBackoffMaxMS,
		s.WakeRetryMinMS, s.WakeRetryMaxMS, s.OperationQueueCapacity, s.IdleTimeoutMS,
		s.MaxMessageBytes, s.MaxToolResultBytes, s.MaxAttachmentBytes, s.MaxMessageAttachments,
		s.ExcerptBytes, s.NormalDelayMS, s.LowDelayMS, s.AmendMS, s.MaxAmendments,
		s.ServiceChangeRatePerS, s.ServiceChangeBurst, s.EventBatchWindowMS,
	}
}

func (v RoomValues) Settings(dormantProbeIntervalMS int64) Settings {
	return Settings{
		WatchInlineObservationMS: v.WatchInlineObservationMS, WatchDecisionDeadlineMS: v.WatchDecisionDeadlineMS,
		JobsRunningPerOwner: v.JobsRunningPerOwner, JobsRunningPerRoom: v.JobsRunningPerRoom,
		NoticeBudgetPerOwner: v.NoticeBudgetPerOwner, JobRetentionHours: v.JobRetentionHours,
		RecoveryBackoffMinMS: v.RecoveryBackoffMinMS, RecoveryBackoffMaxMS: v.RecoveryBackoffMaxMS,
		WakeRetryMinMS: v.WakeRetryMinMS, WakeRetryMaxMS: v.WakeRetryMaxMS,
		OperationQueueCapacity: v.OperationQueueCapacity, IdleTimeoutMS: v.IdleTimeoutMS,
		DormantProbeIntervalMS: dormantProbeIntervalMS, MaxMessageBytes: v.MaxMessageBytes,
		MaxToolResultBytes: v.MaxToolResultBytes, MaxAttachmentBytes: v.MaxAttachmentBytes,
		MaxMessageAttachments: v.MaxMessageAttachments, ExcerptBytes: v.ExcerptBytes,
		NormalDelayMS: v.NormalDelayMS, LowDelayMS: v.LowDelayMS, AmendMS: v.AmendMS,
		MaxAmendments: v.MaxAmendments, ServiceChangeRatePerS: v.ServiceChangeRatePerS,
		ServiceChangeBurst: v.ServiceChangeBurst, EventBatchWindowMS: v.EventBatchWindowMS,
	}
}

func NewSnapshot(s Settings) (Snapshot, error) {
	if err := s.Validate(); err != nil {
		return Snapshot{}, err
	}
	v := RoomValuesFrom(s)
	revision, err := roomRevision(v)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Revision: revision, Values: v}, nil
}

func (s Snapshot) Validate() error {
	if len(s.Revision) != sha256.Size*2 {
		return errors.New("invalid settings revision")
	}
	if _, err := hex.DecodeString(s.Revision); err != nil {
		return errors.New("invalid settings revision")
	}
	values := s.Values.Settings(Defaults().DormantProbeIntervalMS)
	if err := values.Validate(); err != nil {
		return err
	}
	want, err := roomRevision(s.Values)
	if err != nil {
		return err
	}
	if s.Revision != want {
		return errors.New("settings revision does not match its values")
	}
	return nil
}

func roomRevision(values RoomValues) (string, error) {
	raw, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	var object map[string]int64
	if err := json.Unmarshal(raw, &object); err != nil {
		return "", err
	}
	canonical, err := json.Marshal(object) // encoding/json sorts string keys.
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}
