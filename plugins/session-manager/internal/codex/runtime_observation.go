package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"sort"
	"time"
	"unicode/utf8"
)

// RuntimeStatusVersion identifies the private status wire, including optional
// account observations. Older strict readers cannot consume this wire.
const RuntimeStatusVersion = 4
const RuntimeStatusFrameBytes = 24 << 10

// RuntimeObservation contains only facts received from native account events.
// Missing items preserve previous observations; they do not imply zero usage.
type RuntimeObservation struct {
	Plan   *RuntimePlan         `json:"plan,omitempty"`
	Limits []RuntimeLimitWindow `json:"limits,omitempty"`
}
type RuntimePlan struct {
	Name       string    `json:"name"`
	ObservedAt time.Time `json:"observed_at"`
	Source     string    `json:"source"`
}
type RuntimeLimitWindow struct {
	BucketID      string     `json:"bucket_id"`
	BucketLabel   *string    `json:"bucket_label"`
	Slot          string     `json:"slot"`
	Kind          string     `json:"kind"`
	WindowMinutes int64      `json:"window_minutes"`
	UsedPercent   float64    `json:"used_percent"`
	ResetsAt      *time.Time `json:"resets_at"`
	ObservedAt    time.Time  `json:"observed_at"`
	Source        string     `json:"source"`
}

func (r RuntimeObservation) Clone() RuntimeObservation {
	var copy RuntimeObservation
	if r.Plan != nil {
		p := *r.Plan
		copy.Plan = &p
	}
	for _, w := range r.Limits {
		if w.BucketLabel != nil {
			s := *w.BucketLabel
			w.BucketLabel = &s
		}
		if w.ResetsAt != nil {
			at := *w.ResetsAt
			w.ResetsAt = &at
		}
		copy.Limits = append(copy.Limits, w)
	}
	return copy
}
func (r RuntimeObservation) Empty() bool { return r.Plan == nil && len(r.Limits) == 0 }

// RuntimeStatusFits measures the complete encoded envelope, including newline,
// against every legal activity variant. It reserves no arbitrary row count.
func RuntimeStatusFits(r RuntimeObservation) bool {
	for _, status := range []string{"idle", "busy", "unknown"} {
		envelope := struct {
			Version        int                 `json:"version"`
			NativeThreadID string              `json:"native_thread_id,omitempty"`
			Outcome        string              `json:"outcome"`
			Status         string              `json:"status,omitempty"`
			ObservedAt     string              `json:"observed_at,omitempty"`
			Runtime        *RuntimeObservation `json:"runtime,omitempty"`
		}{Version: RuntimeStatusVersion, NativeThreadID: "00000000-0000-0000-0000-000000000000", Outcome: "succeeded", Status: status}
		if status != "unknown" {
			envelope.ObservedAt = "9999-12-31T23:59:59.999999999Z"
		}
		if !r.Empty() {
			envelope.Runtime = &r
		}
		encoded, err := json.Marshal(envelope)
		if err != nil || len(encoded)+1 > RuntimeStatusFrameBytes {
			return false
		}
	}
	return true
}

func runtimeText(s string, n int) bool {
	return utf8.ValidString(s) && len(s) > 0 && utf8.RuneCountInString(s) <= n
}
func runtimeKind(minutes int64) string {
	if minutes == 300 {
		return "five_hour"
	}
	if minutes == 10080 {
		return "weekly"
	}
	return "other"
}

// runtimeObject preserves duplicate-member evidence at the current object
// boundary. Child objects are decoded separately to isolate bad siblings.
func runtimeObject(raw json.RawMessage) (map[string]json.RawMessage, map[string]bool, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	t, e := d.Token()
	if e != nil || t != json.Delim('{') {
		return nil, nil, errors.New("expected object")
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
			return nil, nil, errors.New("expected key")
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
		return nil, nil, errors.New("trailing object data")
	}
	return values, duplicates, nil
}
func nativeString(raw json.RawMessage) (string, bool) {
	if !utf8.Valid(raw) {
		return "", false
	}
	var p *string
	if json.Unmarshal(raw, &p) != nil || p == nil {
		return "", false
	}
	return *p, true
}
func nativeInt(raw json.RawMessage) (int64, bool) {
	var p *int64
	if json.Unmarshal(raw, &p) != nil || p == nil {
		return 0, false
	}
	return *p, true
}

func parseRuntimeEvent(method string, raw json.RawMessage, at time.Time) (RuntimeObservation, []error) {
	var patch RuntimeObservation
	var problems []error
	bad := func() { problems = append(problems, errors.New("invalid native account observation item")) }
	values, dups, err := runtimeObject(raw)
	if err != nil {
		bad()
		return patch, problems
	}
	if method == "account/updated" {
		v, exists := values["planType"]
		if !exists || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return patch, problems
		}
		name, ok := nativeString(v)
		if dups["planType"] || !ok || !runtimeText(name, 64) {
			bad()
			return patch, problems
		}
		patch.Plan = &RuntimePlan{Name: name, ObservedAt: at, Source: "codex.app_server.account_updated"}
		return patch, problems
	}
	if dups["rateLimits"] {
		bad()
		return patch, problems
	}
	patch.Limits, problems = parseRateLimitBucket(values["rateLimits"], at, "codex.app_server.account_rate_limits_updated")
	return patch, problems
}

// parseRateLimitBucket reads the windows of one native rate-limit bucket
// ({limitId, limitName, primary, secondary, ...}); a bad window is dropped
// and reported without losing its siblings.
func parseRateLimitBucket(raw json.RawMessage, at time.Time, source string) ([]RuntimeLimitWindow, []error) {
	return decodeRateLimitBucket(raw, at, source, false)
}

// parseUsageLimitBucket normalizes managed usage at the adapter seam. The
// owner-run runtime observer retains its strict per-item validation.
func parseUsageLimitBucket(raw json.RawMessage, at time.Time, source string) ([]RuntimeLimitWindow, []error) {
	return decodeRateLimitBucket(raw, at, source, true)
}

func decodeRateLimitBucket(raw json.RawMessage, at time.Time, source string, normalize bool) ([]RuntimeLimitWindow, []error) {
	var windows []RuntimeLimitWindow
	var problems []error
	bad := func() { problems = append(problems, errors.New("invalid native account observation item")) }
	bucket, dup, e := runtimeObject(raw)
	if e != nil || dup["limitId"] || dup["limitName"] {
		bad()
		return nil, problems
	}
	id, ok := nativeString(bucket["limitId"])
	if !ok || !runtimeText(id, 128) {
		bad()
		return nil, problems
	}
	var label *string
	if v, exists := bucket["limitName"]; exists && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		s, valid := nativeString(v)
		if dup["limitName"] || !valid || !runtimeText(s, 256) {
			bad()
			return nil, problems
		}
		label = &s
	}
	for _, slot := range []string{"primary", "secondary"} {
		v, exists := bucket[slot]
		if !exists || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			continue
		}
		fields, duplicate, e := runtimeObject(v)
		if e != nil || dup[slot] || len(duplicate) > 0 {
			bad()
			continue
		}
		percent, valid := nativeInt(fields["usedPercent"])
		minutes, validMinutes := nativeInt(fields["windowDurationMins"])
		if !valid || !validMinutes || minutes < 1 || (!normalize && (percent < 0 || percent > 100)) {
			bad()
			continue
		}
		var reset *time.Time
		if v, exists := fields["resetsAt"]; exists && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			seconds, valid := nativeInt(v)
			stamp := time.Unix(seconds, 0).UTC()
			if !valid || stamp.Year() < 1 || stamp.Year() > 9999 {
				if !normalize {
					bad()
					continue
				}
			} else {
				reset = &stamp
			}
		}
		windows = append(windows, RuntimeLimitWindow{BucketID: id, BucketLabel: label, Slot: slot, Kind: runtimeKind(minutes), WindowMinutes: minutes, UsedPercent: float64(max(0, min(100, percent))), ResetsAt: reset, ObservedAt: at, Source: source})
	}
	return windows, problems
}

// admitRuntime admits whole items in stable order, never evicting an existing
// observation to make space. The caller serializes source updates at ingress.
func admitRuntime(cache, patch RuntimeObservation) (RuntimeObservation, []error) {
	current := cache.Clone()
	var problems []error
	admit := func(candidate RuntimeObservation) {
		if RuntimeStatusFits(candidate) {
			current = candidate
		} else {
			problems = append(problems, errors.New("native account observation exceeds private status byte budget"))
		}
	}
	if p := patch.Plan; p != nil && (current.Plan == nil || p.ObservedAt.After(current.Plan.ObservedAt)) {
		candidate := current.Clone()
		v := *p
		candidate.Plan = &v
		admit(candidate)
	}
	windows := patch.Clone().Limits
	sort.Slice(windows, func(i, j int) bool {
		if windows[i].BucketID != windows[j].BucketID {
			return windows[i].BucketID < windows[j].BucketID
		}
		return windows[i].Slot < windows[j].Slot
	})
	for _, w := range windows {
		candidate := current.Clone()
		index := -1
		for i, old := range candidate.Limits {
			if old.BucketID == w.BucketID && old.Slot == w.Slot {
				index = i
				break
			}
		}
		if index >= 0 {
			if !w.ObservedAt.After(candidate.Limits[index].ObservedAt) {
				continue
			}
			candidate.Limits[index] = w
		} else {
			candidate.Limits = append(candidate.Limits, w)
		}
		sort.Slice(candidate.Limits, func(i, j int) bool {
			if candidate.Limits[i].BucketID != candidate.Limits[j].BucketID {
				return candidate.Limits[i].BucketID < candidate.Limits[j].BucketID
			}
			return candidate.Limits[i].Slot < candidate.Limits[j].Slot
		})
		admit(candidate)
	}
	return current, problems
}

func (c *Controller) observeRuntime(method string, raw json.RawMessage, at time.Time) {
	if method != "account/updated" && method != "account/rateLimits/updated" {
		return
	}
	patch, problems := parseRuntimeEvent(method, raw, at)
	c.mu.Lock()
	next, rejected := admitRuntime(c.runtime, patch)
	c.runtime = next
	c.mu.Unlock()
	for range append(problems, rejected...) {
		log.Print("Codex account runtime: discarded invalid or oversized observation item")
	}
}

// RuntimeObservation reads already received facts only. The native thread must
// belong to this controller; no provider or thread read is started here.
func (c *Controller) RuntimeObservation(ctx context.Context, threadID string) (RuntimeObservation, error) {
	if err := ctx.Err(); err != nil {
		return RuntimeObservation{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.observed[threadID]; !ok || c.terminalErr != nil {
		return RuntimeObservation{}, errors.New("native runtime controller unavailable for exact thread")
	}
	return c.runtime.Clone(), nil
}
