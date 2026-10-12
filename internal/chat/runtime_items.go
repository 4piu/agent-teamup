package chat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Runtime documents stay schema-shaped JSON at the domain boundary. The
// connector DTOs are deliberately not imported by the core. Each retained
// item is validated and immutable; its session binding is server-owned.
// Decision: keep schema-shaped immutable items in the core. Serves: per-item
// retention without a core-to-connector dependency. Evidence: DTOs live in
// the connector package, while the public schema is neutral. Alternative:
// move both DTO trees now (unnecessary shared churn). Cost: field validation
// is mirrored here and pinned against public schemas at the HTTP boundary.
type runtimeItem struct {
	SessionID  string
	ObservedAt time.Time
	Group      string
	Data       json.RawMessage
}

type runtimeField func(any) bool

func runtimeText(max int) runtimeField {
	return func(v any) bool {
		s, ok := v.(string)
		return ok && utf8.ValidString(s) && len(s) > 0 && utf8.RuneCountInString(s) <= max
	}
}
func runtimeNullable(check runtimeField) runtimeField {
	return func(v any) bool { return v == nil || check(v) }
}
func runtimeInteger(min int64) runtimeField {
	return func(v any) bool {
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		i, err := n.Int64()
		return err == nil && i >= min
	}
}
func runtimeNumber(max float64) runtimeField {
	return func(v any) bool {
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		f, err := n.Float64()
		return err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) && f >= 0 && f <= max
	}
}
func runtimeDate(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}
func runtimeBool(v any) bool { _, ok := v.(bool); return ok }

// Field checks mirror the public observation schemas, including required
// nullable fields. Omitted groups are not clearing commands.
var runtimeFields = map[string]map[string]runtimeField{
	"harness": {"id": func(v any) bool {
		s, ok := v.(string)
		return ok && runtimeText(64)(s) && reasonCodePattern.MatchString(s)
	}, "version": runtimeNullable(runtimeText(128))},
	"model":        {"id": runtimeText(128), "effort": runtimeNullable(runtimeText(64))},
	"context":      {"used_tokens": runtimeInteger(0), "window_tokens": runtimeNullable(runtimeInteger(0))},
	"limits":       {"bucket_id": runtimeText(128), "bucket_label": runtimeNullable(runtimeText(256)), "slot": runtimeText(64), "kind": runtimeText(16), "window_minutes": runtimeInteger(1), "used_percent": runtimeNumber(100), "resets_at": runtimeNullable(runtimeDate)},
	"plan":         {"name": runtimeText(64)},
	"credits":      {"balance": runtimeNullable(runtimeText(64)), "has_credits": runtimeNullable(runtimeBool), "unlimited": runtimeNullable(runtimeBool)},
	"session_cost": {"usd": runtimeNumber(math.MaxFloat64)},
	"cwd":          {"path": runtimeText(4096)},
	"branch":       {"name": runtimeText(256)},
	"subagents":    {"running": runtimeInteger(0)},
	"compaction":   {"in_progress": runtimeNullable(runtimeBool), "last_finished_at": runtimeNullable(runtimeDate)},
	"title": {"text": runtimeNullable(runtimeText(256)), "kind": runtimeNullable(func(v any) bool {
		return v == "custom" || v == "generated"
	})},
}

func prepareRuntime(data json.RawMessage, now time.Time, skew time.Duration) (map[string]runtimeItem, error) {
	items := map[string]runtimeItem{}
	if len(data) == 0 {
		return items, nil
	}
	var groups map[string]json.RawMessage
	if err := json.Unmarshal(data, &groups); err != nil || groups == nil {
		return nil, fmt.Errorf("%w: runtime must be an object", ErrInvalidRequest)
	}
	for group, raw := range groups {
		fields, known := runtimeFields[group]
		if !known {
			return nil, fmt.Errorf("%w: unknown runtime group %s", ErrInvalidRequest, group)
		}
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return nil, fmt.Errorf("%w: runtime %s must not be null", ErrInvalidRequest, group)
		}
		values := []json.RawMessage{raw}
		if group == "limits" {
			if err := json.Unmarshal(raw, &values); err != nil {
				return nil, fmt.Errorf("%w: limits must be an array", ErrInvalidRequest)
			}
		}
		for _, value := range values {
			var object map[string]any
			decoder := json.NewDecoder(bytes.NewReader(value))
			decoder.UseNumber()
			if err := decoder.Decode(&object); err != nil || object == nil || len(object) != len(fields)+2 {
				return nil, fmt.Errorf("%w: invalid runtime %s fields", ErrInvalidRequest, group)
			}
			for name, check := range fields {
				v, present := object[name]
				if !present || !check(v) {
					return nil, fmt.Errorf("%w: invalid runtime %s.%s", ErrInvalidRequest, group, name)
				}
			}
			source, ok := object["source"].(string)
			if !ok || !runtimeText(128)(source) || strings.IndexFunc(source, func(r rune) bool {
				return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-')
			}) >= 0 {
				return nil, fmt.Errorf("%w: invalid runtime source", ErrInvalidRequest)
			}
			stamp, ok := object["observed_at"].(string)
			at, err := time.Parse(time.RFC3339Nano, stamp)
			if !ok || err != nil || at.IsZero() || at.After(now.Add(skew)) {
				return nil, fmt.Errorf("%w: invalid runtime observation time", ErrInvalidRequest)
			}
			key := group
			if group == "limits" {
				minutes, _ := object["window_minutes"].(json.Number).Int64()
				kind := "other"
				if minutes == 300 {
					kind = "five_hour"
				}
				if minutes == 10080 {
					kind = "weekly"
				}
				if object["kind"] != kind {
					return nil, fmt.Errorf("%w: limit kind does not match window length", ErrInvalidRequest)
				}
				// JSON encoding avoids collisions even when identifiers contain delimiters.
				identity, _ := json.Marshal([]any{object["bucket_id"], object["slot"]})
				key += "/" + string(identity)
			}
			if _, duplicate := items[key]; duplicate {
				return nil, fmt.Errorf("%w: duplicate runtime limit window", ErrInvalidRequest)
			}
			object["observed_at"] = at.UTC().Format(time.RFC3339Nano)
			encoded, err := json.Marshal(object)
			if err != nil {
				return nil, err
			}
			items[key] = runtimeItem{ObservedAt: at.UTC(), Group: group, Data: encoded}
		}
	}
	return items, nil
}

// mergeRuntime makes a candidate without mutating either input. Session
// identity and time are compared independently for each item, not per PUT.
func mergeRuntime(current, patch map[string]runtimeItem, sessionID string) (map[string]runtimeItem, bool) {
	merged := make(map[string]runtimeItem, len(current)+len(patch))
	for key, item := range current {
		merged[key] = item
	}
	changed := false
	for key, item := range patch {
		old, exists := current[key]
		if !exists || old.SessionID != sessionID || item.ObservedAt.After(old.ObservedAt) {
			item.SessionID = sessionID
			merged[key] = item
			changed = true
		}
	}
	return merged, changed
}

func runtimeDocument(items map[string]runtimeItem, online bool, sessionID string) json.RawMessage {
	if len(items) == 0 {
		return nil
	}
	document := map[string]json.RawMessage{"limits": json.RawMessage("[]")}
	for group := range runtimeFields {
		if group != "limits" {
			document[group] = json.RawMessage("null")
		}
	}
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	limits := make([]json.RawMessage, 0)
	for _, key := range keys {
		item := items[key]
		// Validated objects end with '}'. Append a projection-only field;
		// the stored observation bytes never carry historical state.
		data := append(json.RawMessage(nil), item.Data[:len(item.Data)-1]...)
		data = append(data, []byte(`,"historical":`+strconv.FormatBool(!online || item.SessionID != sessionID)+`}`)...)
		if item.Group == "limits" {
			limits = append(limits, data)
		} else {
			document[item.Group] = data
		}
	}
	document["limits"], _ = json.Marshal(limits)
	result, _ := json.Marshal(document)
	return result
}

func (record *agentStatusRecord) historical(state liveMemberState) bool {
	if !state.active || !state.online {
		return true
	}
	if record.sessionID == state.sessionID {
		return false
	}
	for _, item := range record.runtime {
		if item.SessionID == state.sessionID {
			return false
		}
	}
	return true
}

func (hub *liveHub) statusProjectionLocked(memberID string) CurrentAgentStatus {
	record := hub.statuses[memberID]
	result := cloneCurrentAgentStatus(record.current)
	state := hub.members[memberID]
	result.Runtime = runtimeDocument(record.runtime, state.online && state.active, state.sessionID)
	return result
}
