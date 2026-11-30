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
		min, max, never   *int64
	}
	n := func(v int64) *int64 { return &v }
	want := []row{
		{"display_name", "room", "Room name", "text", nil, nil, nil},
		{"on_demand", "room", "Start and stop the room automatically", "boolean", nil, nil, nil},
		{"idle_timeout_ms", "room", "Stop an unused room after", "duration_ms", n(10000), n(86400000), nil},
		{"allow_dismissed_rejoin", "room", "Let removed agents join again", "boolean", nil, nil, nil},
		{"max_message_bytes", "messages", "Longest message", "bytes", n(1024), n(1048576), nil},
		{"land_message_count", "messages", "Messages shown per delivery", "count", n(0), n(100), nil},
		{"excerpt_bytes", "messages", "Excerpt length", "bytes", n(64), n(16384), nil},
		{"max_tool_result_bytes", "messages", "Largest result shown to an agent", "bytes", n(8192), n(16777216), nil},
		{"normal_delay_ms", "delivery", "Wait before a normal message wakes its recipient", "duration_ms", n(0), n(3600000), nil},
		{"low_delay_ms", "delivery", "Wait before a low message wakes its recipient", "duration_ms", n(0), n(86400000), n(-1)},
		{"fetch_interval_ms", "delivery", "How often agents check for mail", "duration_ms", n(1000), n(600000), nil},
		{"max_attachment_bytes", "attachments", "Largest attached file", "bytes", n(1), n(9007199254740991), nil},
		{"max_message_attachments", "attachments", "Files per message", "count", n(1), nil, nil},
		{"attachments_warn_bytes", "attachments", "Warn when attachments use more than", "bytes", n(1048576), n(9007199254740991), nil},
		{"usage_warn_percent", "usage", "Warn when an app's usage reaches", "percent", n(1), n(100), nil},
		{"log_max_bytes", "logs_and_backups", "Start a new log file at", "bytes", n(65536), n(1073741824), nil},
		{"log_keep", "logs_and_backups", "Old log files kept", "count", n(1), n(100), nil},
		{"backup_keep", "logs_and_backups", "Backups kept", "count", n(1), n(1000), nil},
		{"error_reports_address", "error_reports", "Send error reports to", "text", nil, nil, nil},
		{"connection_timeout_ms", "advanced", "Close a silent connection after", "duration_ms", n(10000), n(600000), nil},
		{"dormant_probe_interval_ms", "advanced", "How often a waiting app looks for the room", "duration_ms", n(250), n(60000), nil},
		{"event_batch_window_ms", "advanced", "Gather events for", "duration_ms", n(0), n(2000), nil},
		{"event_retention_ms", "advanced", "Keep the change log for", "duration_ms", n(3600000), n(31536000000), nil},
		{"max_replay_events", "advanced", "Most changes caught up one by one", "count", n(100), n(1000000), nil},
		{"idempotency_ttl_ms", "advanced", "Remember retried requests for", "duration_ms", n(3600000), n(31536000000), nil},
		{"service_change_rate_per_s", "advanced", "Plugin changes per second", "per_second", n(1), n(10000), nil},
		{"service_change_burst", "advanced", "Plugin changes in one burst", "count", n(1), n(100000), nil},
		{"format_version", "advanced", "Settings file format", "format", nil, nil, nil},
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
		if e.Unit == "boolean" || e.Unit == "text" || e.Unit == "format" {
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
