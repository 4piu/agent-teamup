package configprovider

import (
	"reflect"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
)

// TestU1DisplayRows (PAGETIDY U-1): every key has its display row in the
// spec's order, and each bound equals what settings.ValidationErrors accepts.
func TestU1DisplayRows(t *testing.T) {
	type row struct {
		name, group, label, unit string
		min, max, never          *int64
	}
	n := func(v int64) *int64 { return &v }
	want := []row{
		{"display_name", "room", "Room name", "text", nil, nil, nil},
		{"on_demand", "room", "Auto start/stop", "boolean", nil, nil, nil},
		{"idle_timeout_ms", "room", "Idle timeout", "duration_ms", n(10000), n(86400000), nil},
		{"allow_dismissed_rejoin", "room", "Allow rejoin", "boolean", nil, nil, nil},
		{"max_message_bytes", "messages", "Max message size", "bytes", n(1024), n(1048576), nil},
		{"land_message_count", "messages", "Messages per delivery", "count", n(0), n(100), nil},
		{"excerpt_bytes", "messages", "Excerpt length", "bytes", n(64), n(16384), nil},
		{"max_tool_result_bytes", "messages", "Max tool result", "bytes", n(8192), n(16777216), nil},
		{"normal_delay_ms", "delivery", "Normal priority delay", "duration_ms", n(0), n(3600000), nil},
		{"low_delay_ms", "delivery", "Low priority delay", "duration_ms", n(0), n(86400000), n(-1)},
		{"fetch_interval_ms", "delivery", "Message check interval", "duration_ms", n(1000), n(600000), nil},
		{"limit_resume", "delivery", "Resume agent after limit resets", "choice", nil, nil, nil},
		{"limit_retry_interval_ms", "delivery", "Limit retry interval", "duration_ms", n(60000), n(86400000), nil},
		{"idle_reminder_after_ms", "delivery", "Idle reminder", "duration_ms", n(60000), n(86400000), nil},
		{"idle_notice_after_ms", "delivery", "Idle notice", "duration_ms", n(60000), n(86400000), nil},
		{"max_attachment_bytes", "attachments", "Max file size", "bytes", n(1), n(9007199254740991), nil},
		{"max_message_attachments", "attachments", "Files per message", "count", n(1), nil, nil},
		{"attachments_warn_bytes", "attachments", "Attachment warning", "bytes", n(1048576), n(9007199254740991), nil},
		{"usage_warn_percent", "usage", "Usage warning", "percent", n(1), n(100), nil},
		{"log_max_bytes", "logs_and_backups", "Log file size", "bytes", n(65536), n(1073741824), nil},
		{"log_keep", "logs_and_backups", "Logs kept", "count", n(1), n(100), nil},
		{"backup_keep", "logs_and_backups", "Backups kept", "count", n(1), n(1000), nil},
		{"connection_timeout_ms", "advanced", "Connection timeout", "duration_ms", n(10000), n(600000), nil},
		{"dormant_probe_interval_ms", "advanced", "Room check interval", "duration_ms", n(250), n(60000), nil},
		{"event_batch_window_ms", "advanced", "Event batch window", "duration_ms", n(0), n(2000), nil},
		{"event_retention_ms", "advanced", "Change log retention", "duration_ms", n(3600000), n(31536000000), nil},
		{"max_replay_events", "advanced", "Replay limit", "count", n(100), n(1000000), nil},
		{"idempotency_ttl_ms", "advanced", "Retry window", "duration_ms", n(3600000), n(31536000000), nil},
		{"service_change_rate_per_s", "advanced", "Plugin change rate", "per_second", n(1), n(10000), nil},
		{"service_change_burst", "advanced", "Plugin change burst", "count", n(1), n(100000), nil},
		{"format_version", "advanced", "File format", "format", nil, nil, nil},
	}
	entries := EntriesOf(DefaultRoom())
	if len(entries) != len(want) {
		t.Fatalf("%d entries, want %d", len(entries), len(want))
	}
	for i, w := range want {
		e := entries[i]
		if e.Key != w.name || e.Group != w.group || e.Unit != w.unit || e.Label != w.label ||
			!reflect.DeepEqual(e.Minimum, w.min) || !reflect.DeepEqual(e.Maximum, w.max) || !reflect.DeepEqual(e.Never, w.never) {
			t.Errorf("entry %d = %+v, want %+v", i, e, w)
		}
	}
	// Every settings field has a row.
	rt := reflect.TypeOf(settings.Settings{})
	for i := 0; i < rt.NumField(); i++ {
		name := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
		if _, ok := keyByName(name); !ok {
			t.Errorf("setting %s has no display row", name)
		}
	}
	// Each bound is accepted and one beyond it is refused.
	for _, e := range entries {
		if e.Unit == "boolean" || e.Unit == "text" || e.Unit == "format" || e.Unit == "choice" {
			continue
		}
		accepts := func(v int64) bool {
			room := DefaultRoom()
			*settingPointer(&room, e.Key) = v
			if e.Key == "max_message_bytes" || e.Key == "max_message_attachments" || e.Key == "max_tool_result_bytes" {
				room.MaxToolResultBytes = settings.MaxToolResultBytesCeiling
				room.MaxMessageBytes, room.MaxMessageAttachments = 1024, 1
				*settingPointer(&room, e.Key) = v
			}
			return len(room.Settings.ValidationErrors()) == 0
		}
		if !accepts(*e.Minimum) || accepts(*e.Minimum-1) && e.Never == nil {
			t.Errorf("%s: minimum %d not the edge", e.Key, *e.Minimum)
		}
		if e.Maximum != nil && (!accepts(*e.Maximum) || accepts(*e.Maximum+1)) {
			t.Errorf("%s: maximum %d not the edge", e.Key, *e.Maximum)
		}
		if e.Never != nil && !accepts(*e.Never) {
			t.Errorf("%s: never value %d refused", e.Key, *e.Never)
		}
	}
}
