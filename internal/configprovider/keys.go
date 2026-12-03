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
	// kind is "int" for a settings.Settings field, otherwise a special key.
	kind string
}

// Keys lists every key of settings.json in display order.
var Keys = buildKeys()

// displayRows is the order, grouping, friendly name and unit of every key.
// A key of settings.Settings without a row here makes buildKeys panic, which
// the room's unit test reports.
var displayRows = []struct{ Name, Group, Label, Unit string }{
	{"display_name", "room", "Room name", "text"},
	{"on_demand", "room", "Auto start/stop", "boolean"},
	{"idle_timeout_ms", "room", "Idle timeout", "duration_ms"},
	{"allow_dismissed_rejoin", "room", "Allow rejoin", "boolean"},
	{"max_message_bytes", "messages", "Max message size", "bytes"},
	{"land_message_count", "messages", "Messages per delivery", "count"},
	{"excerpt_bytes", "messages", "Excerpt length", "bytes"},
	{"max_tool_result_bytes", "messages", "Max tool result", "bytes"},
	{"normal_delay_ms", "delivery", "Normal priority delay", "duration_ms"},
	{"low_delay_ms", "delivery", "Low priority delay", "duration_ms"},
	{"fetch_interval_ms", "delivery", "Message check interval", "duration_ms"},
	{"limit_resume", "delivery", "Resume agent after limit resets", "choice"},
	{"limit_retry_interval_ms", "delivery", "Limit retry interval", "duration_ms"},
	{"idle_reminder_after_ms", "delivery", "Idle reminder", "duration_ms"},
	{"idle_notice_after_ms", "delivery", "Idle notice", "duration_ms"},
	{"max_attachment_bytes", "attachments", "Max file size", "bytes"},
	{"max_message_attachments", "attachments", "Files per message", "count"},
	{"attachments_warn_bytes", "attachments", "Attachment warning", "bytes"},
	{"usage_warn_percent", "usage", "Usage warning", "percent"},
	{"log_max_bytes", "logs_and_backups", "Log file size", "bytes"},
	{"log_keep", "logs_and_backups", "Logs kept", "count"},
	{"backup_keep", "logs_and_backups", "Backups kept", "count"},
	{"connection_timeout_ms", "advanced", "Connection timeout", "duration_ms"},
	{"dormant_probe_interval_ms", "advanced", "Room check interval", "duration_ms"},
	{"event_batch_window_ms", "advanced", "Event batch window", "duration_ms"},
	{"event_retention_ms", "advanced", "Change log retention", "duration_ms"},
	{"max_replay_events", "advanced", "Replay limit", "count"},
	{"idempotency_ttl_ms", "advanced", "Retry window", "duration_ms"},
	{"service_change_rate_per_s", "advanced", "Plugin change rate", "per_second"},
	{"service_change_burst", "advanced", "Plugin change burst", "count"},
	{"format_version", "advanced", "File format", "format"},
}

var specialKinds = map[string]string{
	"format_version": "format", "on_demand": "bool", "allow_dismissed_rejoin": "bool", "display_name": "display",
}

var specialMeanings = map[string]string{
	"format_version":         "File format; must be 2.",
	"on_demand":              "Whether the room stops itself when idle and starts when something asks for it.",
	"allow_dismissed_rejoin": "Whether a dismissed agent may join the room again.",
	"display_name":           "The room's name shown on the web page. Leave it empty to show none.",
}

var settingMeanings = map[string]string{
	"usage_warn_percent":        "Usage percent at which the page warns that an app's limit window is nearly used.",
	"log_max_bytes":             "Largest size of one Teamup log file before it is rotated.",
	"log_keep":                  "Rotated files kept for each Teamup log, besides the current one.",
	"backup_keep":               "Backups kept in the default backup folder; older ones Teamup made there are removed.",
	"attachments_warn_bytes":    "Attachment space above which Diagnostics shows a notice. Nothing is removed.",
	"idle_timeout_ms":           "How long an unused room stays up before it stops.",
	"dormant_probe_interval_ms": "How often an idle agent looks for the room.",
	"connection_timeout_ms":     "How long a silent connection stays online before the room closes it.",
	"max_message_bytes":         "Largest message text, in bytes.",
	"max_tool_result_bytes":     "Largest result shown to a model.",
	"max_attachment_bytes":      "Largest attached file.",
	"max_message_attachments":   "Most files one message may carry.",
	"excerpt_bytes":             "Length of a message excerpt in history and in notices.",
	"normal_delay_ms":           "How long a normal message waits before it wakes its recipient.",
	"low_delay_ms":              "The same wait for a low message. Never means it waits until something else wakes its recipient.",
	"fetch_interval_ms":         "How often an agent checks for waiting messages.",
	"limit_resume":              "What an agent stopped by its usage limit does once the limit resets: carry on by itself, carry on only when mail is waiting, or wait until you start it.",
	"limit_retry_interval_ms":   "The longest an agent stopped by its usage limit waits before trying again when its app gives no reset time.",
	"idle_reminder_after_ms":    "Wakes an idle agent that still owes a reply.",
	"idle_notice_after_ms":      "Tells the sender if the agent stays idle.",
	"land_message_count":        "The most messages shown in one delivery; 0 shows only a count.",
	"service_change_rate_per_s": "Plugin resource changes accepted per second.",
	"service_change_burst":      "Plugin resource changes accepted in one burst.",
	"event_batch_window_ms":     "How long events are gathered into one batch.",
	"event_retention_ms":        "How long the room keeps its change log for reconnecting apps and pages. One away longer reloads its whole view.",
	"max_replay_events":         "The most changes a reconnecting app or page catches up on one by one. Beyond it, it reloads its whole view.",
	"idempotency_ttl_ms":        "How long a retried request with the same key returns its first result instead of acting again.",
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
		key := Key{Name: row.Name, Label: row.Label, Group: row.Group, Unit: row.Unit}
		if kind, special := specialKinds[row.Name]; special {
			key.kind, key.Meaning = kind, specialMeanings[row.Name]
			key.StartOnly = row.Name == "on_demand"
		} else {
			if !known[row.Name] {
				panic("configprovider: display row for unknown setting " + row.Name)
			}
			delete(known, row.Name)
			key.kind, key.Meaning, key.StartOnly = "int", settingMeanings[row.Name], startOnlySettings[row.Name]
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
			return rv.Field(i).Addr().Interface().(*int64)
		}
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
