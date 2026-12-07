package configprovider

import (
	"reflect"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
)

// TestEverySettingHasADisplayRow : every key has its display row in
// the spec's order, its label, its shown-with switch and its meaning exactly
// as written there, and each bound equals what settings.ValidationErrors
// accepts.
func TestEverySettingHasADisplayRow(t *testing.T) {
	type row struct {
		name, group, label, unit string
		min, max, never          *int64
		shownWith, meaning       string
	}
	n := func(v int64) *int64 { return &v }
	want := []row{
		{"display_name", "room", "Room name", "text", nil, nil, nil, "", "The name shown at the top of the page and in the browser tab. Leave it empty for no name."},
		{"on_demand", "room", "Auto start and stop", "boolean", nil, nil, nil, "", "On: the room starts by itself when an agent or the web page needs it, and stops after it has been unused for a while. Off: it runs only while you start it with teamup start."},
		{"idle_timeout_ms", "room", "Stop the room after", "duration_ms", n(10000), n(86400000), nil, "on_demand", "How long the room keeps running with no agent or page using it before it stops itself. Applies at the next start."},
		{"allow_dismissed_rejoin", "room", "Allow rejoin", "boolean", nil, nil, nil, "", "On: an agent you removed from the room can join it again. Off: it stays out."},
		{"max_message_bytes", "messages", "Max message size", "bytes", n(1024), n(1048576), nil, "", "The longest message anyone can send. A longer one is refused with a note that gives the limit."},
		{"land_message_count", "messages", "Messages per delivery", "count", n(0), n(100), nil, "", "How many waiting messages an agent receives in full at once. Any more are counted, and the agent reads them itself. 0 sends only the count."},
		{"excerpt_bytes", "messages", "Excerpt length", "bytes", n(64), n(16384), nil, "", "How much of a message is quoted in history lists and in notices about it."},
		{"max_tool_result_bytes", "messages", "Max tool result", "bytes", n(8192), n(16777216), nil, "", "The most text an agent receives from one Teamup tool call. Longer results come in pages."},
		{"normal_delay_ms", "delivery", "Normal priority wait", "duration_ms", n(0), n(3600000), nil, "", "How long a normal message waits before it's delivered, so several can arrive together. An agent in the middle of a task gets it when the task ends."},
		{"low_delay_ms", "delivery", "Low priority wait", "duration_ms", n(0), n(86400000), n(-1), "", "How long a low priority message waits before it's delivered."},
		{"idle_reminder", "delivery", "Remind idle agents", "boolean", nil, nil, nil, "", "On: an agent that was asked to reply by a deadline, and sits idle without replying, gets one reminder."},
		{"idle_reminder_after_ms", "delivery", "Remind after", "duration_ms", n(60000), n(86400000), nil, "idle_reminder", "How long the agent sits idle before it's reminded."},
		{"idle_notice", "delivery", "Late reply notice", "boolean", nil, nil, nil, "", "On: when an agent that was asked to reply stays idle, or has stopped, without replying, the person who asked gets one message saying so."},
		{"idle_notice_after_ms", "delivery", "Notify after", "duration_ms", n(60000), n(86400000), nil, "idle_notice", "How long after the reminder the person who asked is told. With reminders off, it counts from when the agent went idle."},
		{"limit_resume", "delivery", "After a usage limit resets", "choice", nil, nil, nil, "", "What an agent that stopped at its app's usage limit does once the limit resets."},
		{"limit_retry_interval_ms", "delivery", "Limit retry wait", "duration_ms", n(60000), n(86400000), nil, "", "The longest an agent stopped at its usage limit waits before trying again, if its app's reset time isn't sooner."},
		{"max_attachment_bytes", "attachments", "Max file size", "bytes", n(1), n(9007199254740991), nil, "", "The largest file anyone can attach. A larger one is refused."},
		{"max_message_attachments", "attachments", "Files per message", "count", n(1), nil, nil, "", "The most files one message can carry."},
		{"attachments_warn_bytes", "attachments", "Attachment space warning", "bytes", n(1048576), n(9007199254740991), nil, "", "When attachments take more space than this, Diagnostics shows a notice. Nothing is deleted."},
		{"usage_warning", "usage", "Usage warning", "boolean", nil, nil, nil, "", "On: when an agent's app has used most of its usage limit, the web page shows a notice, the usage meter turns amber, and the agent is told in its next delivery."},
		{"usage_warn_percent", "usage", "Warn at", "percent", n(1), n(100), nil, "usage_warning", "How much of a usage limit is used before the warning shows."},
		{"log_max_bytes", "logs_and_backups", "Log file size", "bytes", n(65536), n(1073741824), nil, "", "How big one Teamup log file grows before a new one is started."},
		{"log_keep", "logs_and_backups", "Logs kept", "count", n(1), n(100), nil, "", "How many older files are kept for each Teamup log. Older ones are deleted."},
		{"backup_keep", "logs_and_backups", "Backups kept", "count", n(1), n(1000), nil, "", "How many room backups are kept in the backup folder. Older backups Teamup made there are deleted."},
		{"fetch_interval_ms", "advanced", "Message check interval", "duration_ms", n(1000), n(600000), nil, "", "How often each agent's app checks the room for messages that are due. Shorter means messages arrive closer to their wait time; longer means fewer checks."},
		{"connection_timeout_ms", "advanced", "Connection timeout", "duration_ms", n(10000), n(600000), nil, "", "How long an agent or page can go silent before the room treats it as disconnected."},
		{"dormant_probe_interval_ms", "advanced", "Reconnect check", "duration_ms", n(250), n(60000), nil, "", "While the room is stopped, how often agents check whether it's back, so they reconnect soon after it starts."},
		{"event_batch_window_ms", "advanced", "Event batch window", "duration_ms", n(0), n(2000), nil, "", "How long the room gathers changes before sending them together to pages and agents. Applies at the next start."},
		{"event_retention_ms", "advanced", "Change history kept", "duration_ms", n(3600000), n(31536000000), nil, "", "How long the room keeps its list of recent changes. A page or agent away for longer reloads everything when it returns."},
		{"max_replay_events", "advanced", "Catch-up limit", "count", n(100), n(1000000), nil, "", "The most changes a returning page or agent catches up on one by one. With more, it reloads everything instead."},
		{"idempotency_ttl_ms", "advanced", "Repeat protection", "duration_ms", n(3600000), n(31536000000), nil, "", "How long the room recognises a repeated request, such as a send retried after a lost connection, and answers it without doing it twice."},
		{"service_change_rate_per_s", "advanced", "Plugin change rate", "per_second", n(1), n(10000), nil, "", "How many changes from plugins the room accepts per second."},
		{"service_change_burst", "advanced", "Plugin change burst", "count", n(1), n(100000), nil, "", "How many changes from plugins the room accepts at once."},
		{"format_version", "advanced", "File format", "format", nil, nil, nil, "", "The settings file's format version. It can't be changed here."},
	}
	entries := EntriesOf(DefaultRoom())
	if len(entries) != len(want) {
		t.Fatalf("%d entries, want %d", len(entries), len(want))
	}
	for i, w := range want {
		e := entries[i]
		if e.Key != w.name || e.Group != w.group || e.Unit != w.unit || e.Label != w.label ||
			!reflect.DeepEqual(e.Minimum, w.min) || !reflect.DeepEqual(e.Maximum, w.max) || !reflect.DeepEqual(e.Never, w.never) ||
			e.ShownWith != w.shownWith || e.Meaning != w.meaning {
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

// TestReminderAndUsageSwitchesDefaultOnAndRefuseNonBoolean : the three
// switches default to true, take true or false, and anything else is the
// problem line "settings.json: <key>: must be true or false".
func TestReminderAndUsageSwitchesDefaultOnAndRefuseNonBoolean(t *testing.T) {
	for _, e := range EntriesOf(DefaultRoom()) {
		switch e.Key {
		case "idle_reminder", "idle_notice", "usage_warning":
			if e.Default != true || e.Saved != true || e.Unit != "boolean" || e.StartOnly {
				t.Errorf("%s = %+v, want a live boolean defaulting to true", e.Key, e)
			}
		}
	}
	for _, key := range []string{"idle_reminder", "idle_notice", "usage_warning"} {
		root := newRoot(t)
		put(t, root, settingsFile, `{"format_version":2,"`+key+`":false}`)
		state, problems := Check(root, nil)
		if len(problems) != 0 || state.Room.Value(key) != false {
			t.Fatalf("%s false: problems=%v value=%v", key, problems, state.Room.Value(key))
		}
		for _, bad := range []string{`"no"`, `1`, `null`} {
			put(t, root, settingsFile, `{"format_version":2,"`+key+`":`+bad+`}`)
			_, problems := Check(root, nil)
			want := "settings.json: " + key + ": must be true or false"
			if len(problems) != 1 || problems[0].String() != want {
				t.Errorf("%s=%s: problems=%v, want [%s]", key, bad, problems, want)
			}
		}
	}
}
