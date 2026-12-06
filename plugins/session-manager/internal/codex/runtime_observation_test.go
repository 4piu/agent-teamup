package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

var runtimeTestAt = time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)

const runtimeTwoWindows = `{"rateLimits":{"limitId":"codex","primary":{"usedPercent":0,"windowDurationMins":300,"resetsAt":0},"secondary":{"usedPercent":91,"windowDurationMins":10080}}}`

func TestRuntimeIngressTwoWindowsAndOriginalTimes(t *testing.T) {
	c, transport := notificationController(t, nil)
	c.mu.Lock()
	c.observed[notificationThread] = ControllerObservation{}
	c.mu.Unlock()
	if err := transport.emit(map[string]any{"method": "account/rateLimits/updated", "params": json.RawMessage(runtimeTwoWindows)}); err != nil {
		t.Fatal(err)
	}
	notificationBarrier(t, c)
	first, err := c.RuntimeObservation(context.Background(), notificationThread)
	if err != nil || len(first.Limits) != 2 {
		t.Fatalf("runtime=%+v err=%v", first, err)
	}
	p, s := first.Limits[0], first.Limits[1]
	if p.BucketID != s.BucketID || p.Slot != "primary" || s.Slot != "secondary" || p.UsedPercent != 0 || p.Kind != "five_hour" || s.Kind != "weekly" || p.ResetsAt == nil || p.ResetsAt.Unix() != 0 || p.ObservedAt.IsZero() || !p.ObservedAt.Equal(s.ObservedAt) {
		t.Fatalf("windows=%+v", first.Limits)
	}
	// Consecutive readings can have the same wall-clock timestamp on Windows.
	for !time.Now().After(p.ObservedAt) {
		time.Sleep(time.Millisecond)
	}
	if err := transport.emit(map[string]any{"method": "account/rateLimits/updated", "params": json.RawMessage(`{"rateLimits":{"limitId":"codex","primary":{"usedPercent":1,"windowDurationMins":300}}}`)}); err != nil {
		t.Fatal(err)
	}
	emitChurn(t, transport, maximumNotifications+1)
	notificationBarrier(t, c)
	next, _ := c.RuntimeObservation(context.Background(), notificationThread)
	if next.Limits[0].UsedPercent != 1 || !next.Limits[1].ObservedAt.Equal(s.ObservedAt) {
		t.Fatalf("primary update lost sibling: %+v", next)
	}
	repeat, _ := c.RuntimeObservation(context.Background(), notificationThread)
	if !repeat.Limits[0].ObservedAt.Equal(next.Limits[0].ObservedAt) {
		t.Fatal("read refreshed event time")
	}
	repeat.Limits[0].UsedPercent = 99
	again, _ := c.RuntimeObservation(context.Background(), notificationThread)
	if again.Limits[0].UsedPercent != 1 {
		t.Fatal("getter aliased cache")
	}
	if _, err := c.RuntimeObservation(context.Background(), notificationOther); err == nil {
		t.Fatal("wrong thread read cache")
	}
}

func TestRuntimeNativePresenceAndSiblingIsolation(t *testing.T) {
	for name, raw := range map[string]string{
		"null percent":    `{"usedPercent":null,"windowDurationMins":300}`,
		"missing percent": `{"windowDurationMins":300}`,
		"null duration":   `{"usedPercent":0,"windowDurationMins":null}`,
		"zero duration":   `{"usedPercent":0,"windowDurationMins":0}`,
		"overflow":        `{"usedPercent":9223372036854775808,"windowDurationMins":300}`,
		"wrong type":      `{"usedPercent":false,"windowDurationMins":300}`,
		"duplicate":       `{"usedPercent":0,"usedPercent":1,"windowDurationMins":300}`,
		"bad reset":       `{"usedPercent":0,"windowDurationMins":300,"resetsAt":9223372036854775807}`,
	} {
		t.Run(name, func(t *testing.T) {
			raw = `{"rateLimits":{"limitId":"codex","primary":` + raw + `,"secondary":{"usedPercent":0,"windowDurationMins":10080}}}`
			patch, errs := parseRuntimeEvent("account/rateLimits/updated", []byte(raw), runtimeTestAt)
			if len(errs) == 0 || len(patch.Limits) != 1 || patch.Limits[0].Slot != "secondary" {
				t.Fatalf("patch=%+v errors=%v", patch, errs)
			}
		})
	}
	for _, raw := range []string{`{"rateLimits":{"limitId":"a","limitId":"a","primary":{"usedPercent":0,"windowDurationMins":300}}}`, `{"rateLimits":{"limitId":null,"primary":{"usedPercent":0,"windowDurationMins":300}}}`, `{"rateLimits":{},"rateLimits":{}}`} {
		p, e := parseRuntimeEvent("account/rateLimits/updated", []byte(raw), runtimeTestAt)
		if len(e) == 0 || len(p.Limits) != 0 {
			t.Fatalf("ambiguous identity accepted: %s", raw)
		}
	}
	for _, raw := range []string{`{}`, `{"planType":null}`} {
		p, e := parseRuntimeEvent("account/updated", []byte(raw), runtimeTestAt)
		if p.Plan != nil || len(e) != 0 {
			t.Fatalf("absent plan=%+v %v", p, e)
		}
	}
	for _, raw := range []string{`{"planType":0}`, `{"planType":""}`, `{"planType":"pro","planType":"pro"}`} {
		p, e := parseRuntimeEvent("account/updated", []byte(raw), runtimeTestAt)
		if p.Plan != nil || len(e) == 0 {
			t.Fatalf("invalid plan=%+v %v", p, e)
		}
	}
	p, e := parseRuntimeEvent("account/updated", []byte(`{"planType":"unknown","authMode":42}`), runtimeTestAt)
	if len(e) != 0 || p.Plan == nil || p.Plan.Name != "unknown" {
		t.Fatal("actual plan literal lost")
	}
}

func TestRuntimeNativeRuneBounds(t *testing.T) {
	for _, n := range []int{128, 129} {
		raw := fmt.Sprintf(`{"rateLimits":{"limitId":%q,"limitName":%q,"primary":{"usedPercent":0,"windowDurationMins":300}}}`, strings.Repeat("界", n), strings.Repeat("界", 256))
		p, _ := parseRuntimeEvent("account/rateLimits/updated", []byte(raw), runtimeTestAt)
		if (len(p.Limits) == 1) != (n == 128) {
			t.Fatalf("rune bound n=%d", n)
		}
	}
	for _, n := range []int{64, 65} {
		p, _ := parseRuntimeEvent("account/updated", []byte(fmt.Sprintf(`{"planType":%q}`, strings.Repeat("界", n))), runtimeTestAt)
		if (p.Plan != nil) != (n == 64) {
			t.Fatalf("plan bound n=%d", n)
		}
	}
}

func TestRuntimeAdmissionRetainsHistoryAndHasNoCountCap(t *testing.T) {
	var cache RuntimeObservation
	for i := 0; i < 70; i++ {
		raw := fmt.Sprintf(`{"rateLimits":{"limitId":"bucket-%03d","primary":{"usedPercent":0,"windowDurationMins":300}}}`, i)
		patch, _ := parseRuntimeEvent("account/rateLimits/updated", []byte(raw), runtimeTestAt)
		var errs []error
		cache, errs = admitRuntime(cache, patch)
		if len(errs) != 0 {
			t.Fatalf("small bucket %d rejected: %v", i, errs)
		}
	}
	if len(cache.Limits) != 70 {
		t.Fatal("hidden count cap")
	}
	old := cache.Limits[0]
	patch := RuntimeObservation{Limits: []RuntimeLimitWindow{old}}
	patch.Limits[0].UsedPercent = 50
	same, _ := admitRuntime(cache, patch)
	if same.Limits[0].UsedPercent != 0 {
		t.Fatal("equal time replaced")
	}
	// Fill encoded capacity with independently admissible whole windows.
	for i := 70; i < 160; i++ {
		w := old
		w.BucketID = fmt.Sprintf("bucket-%03d", i)
		next, errs := admitRuntime(cache, RuntimeObservation{Limits: []RuntimeLimitWindow{w}})
		if len(errs) > 0 {
			break
		}
		cache = next
	}
	label := strings.Repeat("\x01", 256)
	large := cache.Limits[0]
	large.BucketLabel = &label
	large.ObservedAt = runtimeTestAt.Add(time.Second)
	small := cache.Limits[1]
	small.UsedPercent = 1
	small.ObservedAt = large.ObservedAt
	next, errs := admitRuntime(cache, RuntimeObservation{Limits: []RuntimeLimitWindow{large, small}})
	if len(errs) == 0 || next.Limits[0].BucketLabel != nil || !next.Limits[0].ObservedAt.Equal(old.ObservedAt) || next.Limits[1].UsedPercent != 1 || len(next.Limits) != len(cache.Limits) {
		t.Fatalf("admission lost prior/sibling: %v", errs)
	}
	if !RuntimeStatusFits(next) {
		t.Fatal("admitted oversized cache")
	}
}
