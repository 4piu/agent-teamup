package settings

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
)

// RoomValues is the immutable running-room subset of Settings. Lifecycle-only
// settings are deliberately absent from this wire value.
type RoomValues struct {
	LogMaxBytes           int64  `json:"log_max_bytes"`
	LogKeep               int64  `json:"log_keep"`
	BackupKeep            int64  `json:"backup_keep"`
	AttachmentsWarnBytes  int64  `json:"attachments_warn_bytes"`
	IdleTimeoutMS         int64  `json:"idle_timeout_ms"`
	ConnectionTimeoutMS   int64  `json:"connection_timeout_ms"`
	MaxMessageBytes       int64  `json:"max_message_bytes"`
	MaxToolResultBytes    int64  `json:"max_tool_result_bytes"`
	MaxAttachmentBytes    int64  `json:"max_attachment_bytes"`
	MaxMessageAttachments int64  `json:"max_message_attachments"`
	ExcerptBytes          int64  `json:"excerpt_bytes"`
	NormalDelayMS         int64  `json:"normal_delay_ms"`
	LowDelayMS            int64  `json:"low_delay_ms"`
	FetchIntervalMS       int64  `json:"fetch_interval_ms"`
	LimitResume           string `json:"limit_resume"`
	LimitRetryIntervalMS  int64  `json:"limit_retry_interval_ms"`
	LandMessageCount      int64  `json:"land_message_count"`
	IdleReminderAfterMS   int64  `json:"idle_reminder_after_ms"`
	IdleNoticeAfterMS     int64  `json:"idle_notice_after_ms"`
	ServiceChangeRatePerS int64  `json:"service_change_rate_per_s"`
	ServiceChangeBurst    int64  `json:"service_change_burst"`
	EventBatchWindowMS    int64  `json:"event_batch_window_ms"`
}

// UnmarshalJSON rejects partial and null wire snapshots. Several valid fields
// allow zero, so ordinary struct decoding cannot distinguish zero from absent.
func (v *RoomValues) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return errors.New("settings values must be an object")
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		if err != nil || !ok || fields[name] != nil {
			return errors.New("invalid or duplicate settings value")
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return err
		}
		fields[name] = raw
	}
	if _, err := decoder.Token(); err != nil {
		return err
	}
	var trailing any
	if decoder.Decode(&trailing) != io.EOF {
		return errors.New("trailing settings values data")
	}
	names := []string{
		"log_max_bytes", "log_keep", "backup_keep", "attachments_warn_bytes",
		"idle_timeout_ms", "connection_timeout_ms", "max_message_bytes",
		"max_tool_result_bytes", "max_attachment_bytes", "max_message_attachments", "excerpt_bytes", "normal_delay_ms",
		"low_delay_ms", "service_change_rate_per_s", "service_change_burst", "event_batch_window_ms",
		"fetch_interval_ms", "limit_resume", "limit_retry_interval_ms", "land_message_count", "idle_reminder_after_ms", "idle_notice_after_ms",
	}
	if len(fields) != len(names) {
		return fmt.Errorf("settings values must contain exactly %d fields", len(names))
	}
	for _, name := range names {
		raw, ok := fields[name]
		if !ok || string(raw) == "null" {
			return fmt.Errorf("settings values omitted %s", name)
		}
	}
	type plain RoomValues
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*v = RoomValues(decoded)
	return nil
}

type Snapshot struct {
	Revision string     `json:"revision"`
	Values   RoomValues `json:"values"`
}

func RoomValuesFrom(s Settings) RoomValues {
	return RoomValues{
		s.LogMaxBytes, s.LogKeep, s.BackupKeep, s.AttachmentsWarnBytes,
		s.IdleTimeoutMS, s.ConnectionTimeoutMS,
		s.MaxMessageBytes, s.MaxToolResultBytes, s.MaxAttachmentBytes, s.MaxMessageAttachments,
		s.ExcerptBytes, s.NormalDelayMS, s.LowDelayMS, s.FetchIntervalMS, s.LimitResume, s.LimitRetryIntervalMS, s.LandMessageCount,
		s.IdleReminderAfterMS, s.IdleNoticeAfterMS,
		s.ServiceChangeRatePerS, s.ServiceChangeBurst, s.EventBatchWindowMS,
	}
}

// Settings completes the values with the server-only keys, which a snapshot
// does not carry, at their defaults.
func (v RoomValues) Settings(dormantProbeIntervalMS int64) Settings {
	defaults := Defaults()
	return Settings{
		LogMaxBytes: v.LogMaxBytes, LogKeep: v.LogKeep, BackupKeep: v.BackupKeep, AttachmentsWarnBytes: v.AttachmentsWarnBytes,
		UsageWarnPercent: defaults.UsageWarnPercent,
		IdleReminder:     defaults.IdleReminder, IdleNotice: defaults.IdleNotice, UsageWarning: defaults.UsageWarning,
		EventRetentionMS: defaults.EventRetentionMS, MaxReplayEvents: defaults.MaxReplayEvents, IdempotencyTTLMS: defaults.IdempotencyTTLMS,
		IdleTimeoutMS:          v.IdleTimeoutMS,
		ConnectionTimeoutMS:    v.ConnectionTimeoutMS,
		DormantProbeIntervalMS: dormantProbeIntervalMS, MaxMessageBytes: v.MaxMessageBytes,
		MaxToolResultBytes: v.MaxToolResultBytes, MaxAttachmentBytes: v.MaxAttachmentBytes,
		MaxMessageAttachments: v.MaxMessageAttachments, ExcerptBytes: v.ExcerptBytes,
		NormalDelayMS: v.NormalDelayMS, LowDelayMS: v.LowDelayMS,
		FetchIntervalMS: v.FetchIntervalMS, LandMessageCount: v.LandMessageCount,
		LimitResume: v.LimitResume, LimitRetryIntervalMS: v.LimitRetryIntervalMS,
		IdleReminderAfterMS: v.IdleReminderAfterMS, IdleNoticeAfterMS: v.IdleNoticeAfterMS,
		ServiceChangeRatePerS: v.ServiceChangeRatePerS,
		ServiceChangeBurst:    v.ServiceChangeBurst, EventBatchWindowMS: v.EventBatchWindowMS,
	}
}

// RevisionLength is the number of hex characters in a configuration revision.
const RevisionLength = 12

// NewSnapshot builds a snapshot whose revision is derived from the values
// alone. It is for callers with no configuration folder behind them (defaults,
// tests); a room serves NewSnapshotAt with the configuration revision.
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

// NewSnapshotAt builds the snapshot a room serves: the values it runs with
// under the room's configuration revision, the same value `teamup config show`
// and config.changed carry.
func NewSnapshotAt(revision string, s Settings) (Snapshot, error) {
	if err := s.Validate(); err != nil {
		return Snapshot{}, err
	}
	snapshot := Snapshot{Revision: revision, Values: RoomValuesFrom(s)}
	return snapshot, snapshot.Validate()
}

func (s Snapshot) Validate() error {
	if len(s.Revision) != RevisionLength {
		return errors.New("invalid settings revision")
	}
	if _, err := hex.DecodeString(s.Revision); err != nil || s.Revision != strings.ToLower(s.Revision) {
		return errors.New("invalid settings revision")
	}
	values := s.Values.Settings(Defaults().DormantProbeIntervalMS)
	return values.Validate()
}

func roomRevision(values RoomValues) (string, error) {
	raw, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return "", err
	}
	canonical, err := json.Marshal(object) // encoding/json sorts string keys.
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])[:RevisionLength], nil
}

// EffectiveFor is the room's snapshot with one member's overrides applied. It
// is pure: the overrides come from the caller, so this package knows nothing
// of where they are kept. The revision is the hash of exactly the effective
// values, so a change to one member's overrides never moves another member's
// revision, and a member without overrides gets the hash of the room values.
// An unknown key or a value outside its range is refused, naming the key.
func EffectiveFor(room Snapshot, overrides map[string]int64) (Snapshot, error) {
	values := room.Values
	field := reflect.ValueOf(&values).Elem()
	fieldType := field.Type()
	index := make(map[string]int, fieldType.NumField())
	for i := 0; i < fieldType.NumField(); i++ {
		name := strings.Split(fieldType.Field(i).Tag.Get("json"), ",")[0]
		if name != "limit_resume" && name != "limit_retry_interval_ms" {
			index[name] = i
		}
	}
	names := make([]string, 0, len(overrides))
	for name := range overrides {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		i, known := index[name]
		if !known {
			return Snapshot{}, fmt.Errorf("%s is not a setting a member can override", name)
		}
		field.Field(i).SetInt(overrides[name])
	}
	if err := values.Settings(Defaults().DormantProbeIntervalMS).Validate(); err != nil {
		return Snapshot{}, err
	}
	revision, err := roomRevision(values)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Revision: revision, Values: values}, nil
}
