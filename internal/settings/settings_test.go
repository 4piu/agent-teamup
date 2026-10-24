package settings

import (
	"github.com/4piu/agent-teamup/internal/messagewire"
	"reflect"
	"strings"
	"testing"
)

func TestDefaultsAndResolveAreExplicitAndCopied(t *testing.T) {
	want := Settings{5000, 35000, 100, 1000, 200, 720, 5000, 300000, 60000, 900000, 8, 600000, 2000, 16384, 65536, 8192, 25 << 20, 10, 2048, 60000, 1800000, 20000, 3, 100, 500, 100, 60000}
	got, err := Resolve(nil)
	if err != nil || got != want || Defaults() != want {
		t.Fatalf("defaults=%+v err=%v", got, err)
	}
	selected := want
	selected.OperationQueueCapacity = 3
	got, err = Resolve(&selected)
	if err != nil || got != selected {
		t.Fatalf("explicit=%+v err=%v", got, err)
	}
	selected.OperationQueueCapacity = 4
	if got.OperationQueueCapacity != 3 {
		t.Fatal("resolved settings alias caller memory")
	}
	if _, err := Resolve(&Settings{}); err == nil {
		t.Fatal("explicit zero settings defaulted silently")
	}
}

func TestEverySettingRangeAndCrossRule(t *testing.T) {
	for _, value := range []int64{-1, 0, 8192, 1 << 30} {
		s := Defaults()
		s.WakeInboxBytes = value
		err := s.Validate()
		if value < 0 && (err == nil || !strings.Contains(err.Error(), "wake_inbox_bytes")) {
			t.Fatalf("invalid wake_inbox_bytes %d: %v", value, err)
		}
		if value >= 0 && err != nil {
			t.Fatalf("valid wake_inbox_bytes %d: %v", value, err)
		}
	}
	for _, tc := range []struct {
		field, name string
		min, max    int64
	}{
		{"WatchInlineObservationMS", "watch_inline_observation_ms", 100, 60000},
		{"WatchDecisionDeadlineMS", "watch_decision_deadline_ms", 1100, 600000},
		{"JobsRunningPerOwner", "jobs_running_per_owner", 1, 10000},
		{"JobsRunningPerRoom", "jobs_running_per_room", 1, 100000},
		{"NoticeBudgetPerOwner", "notice_budget_per_owner", 2, 100000},
		{"JobRetentionHours", "job_retention_hours", 1, 87600},
		{"RecoveryBackoffMinMS", "recovery_backoff_min_ms", 100, 3600000},
		{"RecoveryBackoffMaxMS", "recovery_backoff_max_ms", 100, 3600000},
		{"WakeRetryMinMS", "wake_retry_min_ms", 1000, 3600000},
		{"WakeRetryMaxMS", "wake_retry_max_ms", 60000, 86400000},
		{"OperationQueueCapacity", "operation_queue_capacity", 1, 1000},
		{"IdleTimeoutMS", "idle_timeout_ms", 10000, 86400000},
		{"DormantProbeIntervalMS", "dormant_probe_interval_ms", 250, 60000},
		{"MaxMessageBytes", "max_message_bytes", 1024, 1 << 20},
		{"MaxToolResultBytes", "max_tool_result_bytes", 8192, 16 << 20},
		{"ExcerptBytes", "excerpt_bytes", 64, 16384},
		{"MaxAttachmentBytes", "max_attachment_bytes", 1, 1<<53 - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, value := range []int64{tc.min - 1, tc.min, tc.max, tc.max + 1} {
				s := Defaults()
				// Select compatible other fields so this tests the named range.
				s.WatchInlineObservationMS = 100
				s.WatchDecisionDeadlineMS = 600000
				s.JobsRunningPerOwner = 1
				s.JobsRunningPerRoom = 100000
				s.RecoveryBackoffMinMS = 100
				s.RecoveryBackoffMaxMS = 3600000
				s.WakeRetryMinMS = 1000
				s.WakeRetryMaxMS = 86400000
				s.MaxMessageBytes = 1024
				s.MaxToolResultBytes = 16 << 20
				s.MaxMessageAttachments = 1
				reflect.ValueOf(&s).Elem().FieldByName(tc.field).SetInt(value)
				err := s.Validate()
				valid := value >= tc.min && value <= tc.max
				if valid && err != nil {
					t.Fatalf("boundary %d: %v", value, err)
				}
				if !valid && (err == nil || !strings.Contains(err.Error(), tc.name)) {
					t.Fatalf("invalid %d: %v", value, err)
				}
			}
		})
	}
	for _, tc := range []struct {
		name   string
		change func(*Settings)
	}{
		{"watch_decision_deadline_ms", func(s *Settings) { s.WatchDecisionDeadlineMS = s.WatchInlineObservationMS + 999 }},
		{"jobs_running_per_room", func(s *Settings) { s.JobsRunningPerRoom = s.JobsRunningPerOwner - 1 }},
		{"recovery_backoff_min_ms", func(s *Settings) { s.RecoveryBackoffMinMS = s.RecoveryBackoffMaxMS + 1 }},
		{"wake_retry_min_ms", func(s *Settings) { s.WakeRetryMinMS = s.WakeRetryMaxMS + 1 }},
		{"max_tool_result_bytes", func(s *Settings) { s.MaxToolResultBytes = minimumReceipt(t, s) - 1 }},
		{"max_tool_result_bytes", func(s *Settings) {
			// More attachments than the result budget can describe.
			s.MaxMessageAttachments = s.MaxMessageAttachments * 100
		}},
		{"max_tool_result_bytes", func(s *Settings) { s.MaxMessageAttachments = 1 << 62 }},
		{"max_message_attachments", func(s *Settings) { s.MaxMessageAttachments = 0 }},
	} {
		s := Defaults()
		tc.change(&s)
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), tc.name) {
			t.Fatalf("cross rule %s: %v", tc.name, err)
		}
	}
	s := Defaults()
	s.WatchDecisionDeadlineMS = s.WatchInlineObservationMS + 1000
	s.JobsRunningPerRoom = s.JobsRunningPerOwner
	s.RecoveryBackoffMaxMS = s.RecoveryBackoffMinMS
	s.MaxToolResultBytes = minimumReceipt(t, &s)
	if err := s.Validate(); err != nil {
		t.Fatalf("equality boundaries: %v", err)
	}
}

func TestNotificationBatchSettingsAreBounded(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*Settings, int64)
		bad  []int64
		good []int64
	}{
		{"normal_delay_ms", func(s *Settings, v int64) { s.NormalDelayMS = v }, []int64{-1, 3600001}, []int64{0, 60000, 3600000}},
		{"low_delay_ms", func(s *Settings, v int64) { s.LowDelayMS = v }, []int64{-2, 86400001}, []int64{-1, 0, 1800000, 86400000}},
		{"amend_ms", func(s *Settings, v int64) { s.AmendMS = v }, []int64{-1, 600001}, []int64{0, 20000, 600000}},
		{"max_amendments", func(s *Settings, v int64) { s.MaxAmendments = v }, []int64{-1, 101}, []int64{0, 3, 100}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, value := range tc.bad {
				s := Defaults()
				tc.set(&s, value)
				if err := s.Validate(); err == nil {
					t.Fatalf("%s=%d accepted", tc.name, value)
				}
			}
			for _, value := range tc.good {
				s := Defaults()
				tc.set(&s, value)
				if err := s.Validate(); err != nil {
					t.Fatalf("%s=%d: %v", tc.name, value, err)
				}
			}
		})
	}
}

func minimumReceipt(t *testing.T, s *Settings) int64 {
	t.Helper()
	minimum, ok := messagewire.MinimumSendReceiptBytes(s.MaxMessageBytes, s.MaxMessageAttachments)
	if !ok {
		t.Fatal("minimum receipt overflowed")
	}
	return minimum
}
