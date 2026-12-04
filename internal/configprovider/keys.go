// Package configprovider is the only code that reads or writes the room's
// configuration folder, .teamup/config/. It loads and checks every file,
// reloads all of them at once, and writes one section at a time under a
// digest check, so a hand edit that was not reloaded is never overwritten.
package configprovider

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/settings"
)

// FormatVersion is the value settings.json must carry in format_version.
const FormatVersion = 2

// Key is one setting in settings.json. The table below is the only list of
// names: the loader, `teamup config show`, the writer and the configuration
// document all read it.
type Key struct {
	Name      string
	StartOnly bool
	Meaning   string
	// Label, Group and Unit are the display fields of GET /v1/config.
	Label, Group, Unit string
	// Minimum, Maximum and Never come from settings.RangeOf, the room's one
	// source for what a setting accepts; nil when the setting has none.
	Minimum, Maximum, Never *int64
	// ShownWith is the key of a boolean entry whose true value makes this
	// entry matter ("" for none). Display only: the room applies a hidden
	// entry's saved value unchanged.
	ShownWith string
	// kind is "int" for a settings.Settings field, otherwise a special key.
	kind string
}

// Keys lists every key of settings.json in display order.
var Keys = buildKeys()

// displayRows is the order, grouping, friendly name and unit of every key.
// A key of settings.Settings without a row here makes buildKeys panic, which
// the room's unit test reports.
var displayRows = []struct{ Name, Group, Label, Unit, ShownWith string }{
	{"display_name", "room", "Room name", "text", ""},
	{"on_demand", "room", "Auto start and stop", "boolean", ""},
	{"idle_timeout_ms", "room", "Stop the room after", "duration_ms", "on_demand"},
	{"allow_dismissed_rejoin", "room", "Allow rejoin", "boolean", ""},
	{"max_message_bytes", "messages", "Max message size", "bytes", ""},
	{"land_message_count", "messages", "Messages per delivery", "count", ""},
	{"excerpt_bytes", "messages", "Excerpt length", "bytes", ""},
	{"max_tool_result_bytes", "messages", "Max tool result", "bytes", ""},
	{"normal_delay_ms", "delivery", "Normal priority wait", "duration_ms", ""},
	{"low_delay_ms", "delivery", "Low priority wait", "duration_ms", ""},
	{"idle_reminder", "delivery", "Remind idle agents", "boolean", ""},
	{"idle_reminder_after_ms", "delivery", "Remind after", "duration_ms", "idle_reminder"},
	{"idle_notice", "delivery", "Late reply notice", "boolean", ""},
	{"idle_notice_after_ms", "delivery", "Notify after", "duration_ms", "idle_notice"},
	{"limit_resume", "delivery", "After a usage limit resets", "choice", ""},
	{"limit_retry_interval_ms", "delivery", "Limit retry wait", "duration_ms", ""},
	{"max_attachment_bytes", "attachments", "Max file size", "bytes", ""},
	{"max_message_attachments", "attachments", "Files per message", "count", ""},
	{"attachments_warn_bytes", "attachments", "Attachment space warning", "bytes", ""},
	{"usage_warning", "usage", "Usage warning", "boolean", ""},
	{"usage_warn_percent", "usage", "Warn at", "percent", "usage_warning"},
	{"log_max_bytes", "logs_and_backups", "Log file size", "bytes", ""},
	{"log_keep", "logs_and_backups", "Logs kept", "count", ""},
	{"backup_keep", "logs_and_backups", "Backups kept", "count", ""},
	{"fetch_interval_ms", "advanced", "Message check interval", "duration_ms", ""},
	{"connection_timeout_ms", "advanced", "Connection timeout", "duration_ms", ""},
	{"dormant_probe_interval_ms", "advanced", "Reconnect check", "duration_ms", ""},
	{"event_batch_window_ms", "advanced", "Event batch window", "duration_ms", ""},
	{"event_retention_ms", "advanced", "Change history kept", "duration_ms", ""},
	{"max_replay_events", "advanced", "Catch-up limit", "count", ""},
	{"idempotency_ttl_ms", "advanced", "Repeat protection", "duration_ms", ""},
	{"service_change_rate_per_s", "advanced", "Plugin change rate", "per_second", ""},
	{"service_change_burst", "advanced", "Plugin change burst", "count", ""},
	{"format_version", "advanced", "File format", "format", ""},
}

var specialKinds = map[string]string{
	"format_version": "format", "on_demand": "bool", "allow_dismissed_rejoin": "bool", "display_name": "display",
	"idle_reminder": "switch", "idle_notice": "switch", "usage_warning": "switch",
}

// meanings is every entry's English meaning, the text of the page's info
// icon. The page's catalog carries the same text (AT-500 T-1).
var meanings = map[string]string{
	"display_name":              "The name shown at the top of the page and in the browser tab. Leave it empty for no name.",
	"on_demand":                 "On: the room starts by itself when an agent or the web page needs it, and stops after it has been unused for a while. Off: it runs only while you start it with teamup start.",
	"idle_timeout_ms":           "How long the room keeps running with no agent or page using it before it stops itself. Applies at the next start.",
	"allow_dismissed_rejoin":    "On: an agent you removed from the room can join it again. Off: it stays out.",
	"max_message_bytes":         "The longest message anyone can send. A longer one is refused with a note that gives the limit.",
	"land_message_count":        "How many waiting messages an agent receives in full at once. Any more are counted, and the agent reads them itself. 0 sends only the count.",
	"excerpt_bytes":             "How much of a message is quoted in history lists and in notices about it.",
	"max_tool_result_bytes":     "The most text an agent receives from one Teamup tool call. Longer results come in pages.",
	"normal_delay_ms":           "How long a normal message waits before it's delivered, so several can arrive together. An agent in the middle of a task gets it when the task ends.",
	"low_delay_ms":              "How long a low priority message waits before it's delivered.",
	"idle_reminder":             "On: an agent that was asked to reply by a deadline, and sits idle without replying, gets one reminder.",
	"idle_reminder_after_ms":    "How long the agent sits idle before it's reminded.",
	"idle_notice":               "On: when an agent that was asked to reply stays idle, or has stopped, without replying, the person who asked gets one message saying so.",
	"idle_notice_after_ms":      "How long after the reminder the person who asked is told. With reminders off, it counts from when the agent went idle.",
	"limit_resume":              "What an agent that stopped at its app's usage limit does once the limit resets.",
	"limit_retry_interval_ms":   "The longest an agent stopped at its usage limit waits before trying again, if its app's reset time isn't sooner.",
	"max_attachment_bytes":      "The largest file anyone can attach. A larger one is refused.",
	"max_message_attachments":   "The most files one message can carry.",
	"attachments_warn_bytes":    "When attachments take more space than this, Diagnostics shows a notice. Nothing is deleted.",
	"usage_warning":             "On: when an agent's app has used most of its usage limit, the web page shows a notice, the usage meter turns amber, and the agent is told in its next delivery.",
	"usage_warn_percent":        "How much of a usage limit is used before the warning shows.",
	"log_max_bytes":             "How big one Teamup log file grows before a new one is started.",
	"log_keep":                  "How many older files are kept for each Teamup log. Older ones are deleted.",
	"backup_keep":               "How many room backups are kept in the backup folder. Older backups Teamup made there are deleted.",
	"fetch_interval_ms":         "How often each agent's app checks the room for messages that are due. Shorter means messages arrive closer to their wait time; longer means fewer checks.",
	"connection_timeout_ms":     "How long an agent or page can go silent before the room treats it as disconnected.",
	"dormant_probe_interval_ms": "While the room is stopped, how often agents check whether it's back, so they reconnect soon after it starts.",
	"event_batch_window_ms":     "How long the room gathers changes before sending them together to pages and agents. Applies at the next start.",
	"event_retention_ms":        "How long the room keeps its list of recent changes. A page or agent away for longer reloads everything when it returns.",
	"max_replay_events":         "The most changes a returning page or agent catches up on one by one. With more, it reloads everything instead.",
	"idempotency_ttl_ms":        "How long the room recognises a repeated request, such as a send retried after a lost connection, and answers it without doing it twice.",
	"service_change_rate_per_s": "How many changes from plugins the room accepts per second.",
	"service_change_burst":      "How many changes from plugins the room accepts at once.",
	"format_version":            "The settings file's format version. It can't be changed here.",
}

var startOnlySettings = map[string]bool{"idle_timeout_ms": true, "event_batch_window_ms": true}

func buildKeys() []Key {
	known := map[string]bool{}
	rt := reflect.TypeOf(settings.Settings{})
	for i := 0; i < rt.NumField(); i++ {
		known[strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]] = true
	}
	keys := make([]Key, 0, len(displayRows))
	for _, row := range displayRows {
		key := Key{Name: row.Name, Label: row.Label, Group: row.Group, Unit: row.Unit, ShownWith: row.ShownWith, Meaning: meanings[row.Name]}
		if kind, special := specialKinds[row.Name]; special {
			delete(known, row.Name)
			key.kind = kind
			key.StartOnly = row.Name == "on_demand"
		} else {
			if !known[row.Name] {
				panic("configprovider: display row for unknown setting " + row.Name)
			}
			delete(known, row.Name)
			key.kind, key.StartOnly = "int", startOnlySettings[row.Name]
			if row.Unit == "choice" {
				key.kind = "choice"
			}
			if r, ok := settings.RangeOf(row.Name); ok {
				min := r.Min
				key.Minimum = &min
				if !r.NoMax {
					max := r.Max
					key.Maximum = &max
				}
				if row.Name == "low_delay_ms" {
					never := int64(settings.NeverDelay)
					key.Never = &never
				}
			}
		}
		keys = append(keys, key)
	}
	for name := range known {
		panic("configprovider: no display row for setting " + name)
	}
	return keys
}

// OverrideKeys are the only settings a member may override in
// config/members/<member-id>.json. It is the single list; the allowed set and
// the ranges (the same as the room-wide ones) are enforced when a file loads.
var OverrideKeys = []string{"normal_delay_ms", "low_delay_ms", "fetch_interval_ms", "land_message_count"}

// RemovedKeys are refused with a message that says why, instead of a bare
// unknown key. The first three predate this release; the nine after them were
// loaded but never used by anything.
var RemovedKeys = map[string]string{
	"reply_grace_ms":              "was removed; a deadline acts once, with no grace step; delete the key",
	"wake_retry_min_ms":           "was removed; agents receive messages directly now, so there is no wake to retry; delete the key",
	"wake_retry_max_ms":           "was removed; agents receive messages directly now, so there is no wake to retry; delete the key",
	"wake_inbox_bytes":            "was removed; delivered messages replace the wake summary; delete the key",
	"amend_ms":                    "was removed; there are no wake amendments any more; delete the key",
	"max_amendments":              "was removed; there are no wake amendments any more; delete the key",
	"wake_reminder_interval_ms":   "was removed; there is no periodic reminder wake any more; delete the key",
	"wake_coalesce_ms":            "was removed; replaced by normal_delay_ms",
	"low_wake_after_ms":           "was removed; replaced by low_delay_ms (-1 means never)",
	"watch_inline_observation_ms": "was removed; nothing used this setting; delete the key",
	"watch_decision_deadline_ms":  "was removed; nothing used this setting; delete the key",
	"jobs_running_per_owner":      "was removed; nothing used this setting; delete the key",
	"jobs_running_per_room":       "was removed; nothing used this setting; delete the key",
	"notice_budget_per_owner":     "was removed; nothing used this setting; delete the key",
	"job_retention_hours":         "was removed; nothing used this setting; delete the key",
	"recovery_backoff_min_ms":     "was removed; nothing used this setting; delete the key",
	"recovery_backoff_max_ms":     "was removed; nothing used this setting; delete the key",
	"operation_queue_capacity":    "was removed; nothing used this setting; delete the key",
	"land_message_bytes":          "was removed; a landed message is always shown whole; delete the key",
	"land_batch_bytes":            "was removed; a landing holds as many whole messages as the app accepts, up to land_message_count; delete the key",
	"agents_after_server_restart": "retired; it is now restart_policy.default in plugins/teamup.session-manager.json",
}

func keyByName(name string) (Key, bool) {
	for _, key := range Keys {
		if key.Name == name {
			return key, true
		}
	}
	return Key{}, false
}

// Room is the typed content of settings.json with defaults applied.
type Room struct {
	settings.Settings
	OnDemand             bool
	AllowDismissedRejoin bool
	DisplayName          *string
}

// DefaultRoom is the room when settings.json is missing or sparse.
func DefaultRoom() Room {
	return Room{Settings: settings.Defaults(), OnDemand: true}
}

func settingPointer(room *Room, name string) *int64 {
	rv := reflect.ValueOf(&room.Settings).Elem()
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		if strings.Split(rt.Field(i).Tag.Get("json"), ",")[0] == name {
			p, _ := rv.Field(i).Addr().Interface().(*int64)
			return p
		}
	}
	return nil
}

// switchPointer returns the boolean field of a room switch, nil for others.
func switchPointer(room *Room, name string) *bool {
	switch name {
	case "idle_reminder":
		return &room.IdleReminder
	case "idle_notice":
		return &room.IdleNotice
	case "usage_warning":
		return &room.UsageWarning
	}
	return nil
}

// Value returns a key's resolved value as it is written in the file.
func (r Room) Value(name string) any {
	switch name {
	case "format_version":
		return FormatVersion
	case "limit_resume":
		return r.LimitResume
	case "on_demand":
		return r.OnDemand
	case "allow_dismissed_rejoin":
		return r.AllowDismissedRejoin
	case "display_name":
		if r.DisplayName == nil {
			return nil
		}
		return *r.DisplayName
	}
	if p := switchPointer(&r, name); p != nil {
		return *p
	}
	if p := settingPointer(&r, name); p != nil {
		return *p
	}
	return nil
}

// applyKey sets one key from its JSON value. It reports the reason a value
// is refused, or "" when it is accepted. Range and cross-key rules are
// checked afterwards on the whole room.
func applyKey(room *Room, key Key, raw json.RawMessage) string {
	switch key.kind {
	case "format":
		var v int
		if json.Unmarshal(raw, &v) != nil || v != FormatVersion {
			return fmt.Sprintf("must be %d", FormatVersion)
		}
	case "bool":
		var v *bool
		if json.Unmarshal(raw, &v) != nil || v == nil {
			return "must be true or false"
		}
		if key.Name == "on_demand" {
			room.OnDemand = *v
		} else {
			room.AllowDismissedRejoin = *v
		}
	case "switch":
		var v *bool
		if json.Unmarshal(raw, &v) != nil || v == nil {
			return "must be true or false"
		}
		*switchPointer(room, key.Name) = *v
	case "display":
		var v *string
		if json.Unmarshal(raw, &v) != nil {
			return "must be a string or null"
		}
		if v == nil {
			room.DisplayName = nil
			return ""
		}
		trimmed := strings.TrimSpace(*v)
		if n := utf8.RuneCountInString(trimmed); n < 1 || n > 128 || strings.ContainsFunc(trimmed, unicode.IsControl) {
			return "must be 1 to 128 characters with no control characters"
		}
		room.DisplayName = &trimmed
	case "choice":
		var v *string
		if json.Unmarshal(raw, &v) != nil || v == nil {
			return "must be always, mail, or never"
		}
		room.LimitResume = *v
	case "int":
		var v *int64
		if json.Unmarshal(raw, &v) != nil || v == nil {
			return "must be an integer"
		}
		*settingPointer(room, key.Name) = *v
	}
	return ""
}
