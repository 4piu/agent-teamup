package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// managedRuntimeObject detects repeated JSON members without decoding children,
// allowing a malformed telemetry row to be refused independently of activity.
func managedRuntimeObject(raw json.RawMessage) (map[string]json.RawMessage, map[string]bool, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	t, e := d.Token()
	if e != nil || t != json.Delim('{') {
		return nil, nil, errors.New("expected runtime object")
	}
	values := map[string]json.RawMessage{}
	duplicates := map[string]bool{}
	for d.More() {
		t, e = d.Token()
		if e != nil {
			return nil, nil, e
		}
		key, ok := t.(string)
		if !ok {
			return nil, nil, errors.New("invalid object key")
		}
		var v json.RawMessage
		if e = d.Decode(&v); e != nil {
			return nil, nil, e
		}
		if _, ok = values[key]; ok {
			duplicates[key] = true
		}
		values[key] = v
	}
	if _, e = d.Token(); e != nil {
		return nil, nil, e
	}
	if _, e = d.Token(); e != io.EOF {
		return nil, nil, errors.New("trailing runtime data")
	}
	return values, duplicates, nil
}

func managedRuntimeItem(raw json.RawMessage, nullable map[string]bool, fields ...string) bool {
	if !utf8.Valid(raw) {
		return false
	}
	object, duplicates, err := managedRuntimeObject(raw)
	if err != nil || len(duplicates) > 0 || len(object) != len(fields) {
		return false
	}
	for _, name := range fields {
		v, ok := object[name]
		if !ok || (!nullable[name] && bytes.Equal(bytes.TrimSpace(v), []byte("null"))) {
			return false
		}
	}
	return true
}

func decodeManagedRuntime(raw json.RawMessage) (connectorchat.RuntimePatch, error) {
	var patch connectorchat.RuntimePatch
	if len(raw) == 0 {
		return patch, nil
	}
	var problems []error
	bad := func() { problems = append(problems, errors.New("invalid managed Codex runtime item")) }
	groups, duplicates, err := managedRuntimeObject(raw)
	if err != nil {
		return patch, err
	}
	for name := range groups {
		if name != "plan" && name != "limits" {
			bad()
		}
	}
	if v, ok := groups["plan"]; ok {
		var item connectorchat.RuntimePlan
		if duplicates["plan"] || !managedRuntimeItem(v, nil, "name", "observed_at", "source") || json.Unmarshal(v, &item) != nil {
			bad()
		} else {
			candidate := connectorchat.RuntimePatch{Plan: &item}
			if candidate.Validate() != nil {
				bad()
			} else {
				patch.Plan = &item
			}
		}
	}
	if v, ok := groups["limits"]; ok {
		var rows []json.RawMessage
		if duplicates["limits"] || bytes.Equal(bytes.TrimSpace(v), []byte("null")) || json.Unmarshal(v, &rows) != nil {
			bad()
		} else {
			// Count identities before row validation so an otherwise malformed duplicate
			// cannot choose which copy of an ambiguous key survives.
			counts := map[[2]string]int{}
			keys := make([][2]string, len(rows))
			for i, row := range rows {
				object, dup, e := managedRuntimeObject(row)
				if e != nil || dup["bucket_id"] || dup["slot"] {
					continue
				}
				var bucket, slot *string
				if json.Unmarshal(object["bucket_id"], &bucket) == nil && json.Unmarshal(object["slot"], &slot) == nil && bucket != nil && slot != nil {
					keys[i] = [2]string{*bucket, *slot}
					counts[keys[i]]++
				}
			}
			for i, row := range rows {
				var item connectorchat.RuntimeLimitWindow
				if counts[keys[i]] != 1 || !managedRuntimeItem(row, map[string]bool{"bucket_label": true, "resets_at": true}, "bucket_id", "bucket_label", "slot", "kind", "window_minutes", "used_percent", "resets_at", "observed_at", "source") || json.Unmarshal(row, &item) != nil || (item.Slot != "primary" && item.Slot != "secondary") {
					bad()
					continue
				}
				candidate := connectorchat.RuntimePatch{Limits: []connectorchat.RuntimeLimitWindow{item}}
				if candidate.Validate() != nil {
					bad()
					continue
				}
				patch.Limits = append(patch.Limits, item)
			}
		}
	}
	sort.Slice(patch.Limits, func(i, j int) bool {
		if patch.Limits[i].BucketID != patch.Limits[j].BucketID {
			return patch.Limits[i].BucketID < patch.Limits[j].BucketID
		}
		return patch.Limits[i].Slot < patch.Limits[j].Slot
	})
	return patch, errors.Join(problems...)
}

// reportManagedRuntimeAttempt diagnoses each failed managed attempt independently
// of the BYOC observer's lifetime warning. Categories keep the line bounded and
// exclude native payloads, server error text and credentials.
// Decision: report per attempt at the existing status cadence. This makes later
// omissions visible without another lifetime cache; persistent failures repeat.
func reportManagedRuntimeAttempt(readOrDecodeErr, publicationErr error) {
	if readOrDecodeErr == nil && publicationErr == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "Teamup: managed Codex runtime observation failed (read_or_decode=%t, publication=%t).\n", readOrDecodeErr != nil, publicationErr != nil)
}
