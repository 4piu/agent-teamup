package copilotadapter

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup/teamuptest"
)

func TestQuotaWindows(t *testing.T) {
	const sample = `{"quotaSnapshots":{"chat":{"entitlementRequests":0,"isUnlimitedEntitlement":true,"remainingPercentage":100},"premium_interactions":{"entitlementRequests":200,"isUnlimitedEntitlement":false,"remainingPercentage":95.6,"resetDate":"2026-11-29T14:12:25.544Z"}}}`
	reset := time.Date(2026, time.November, 29, 14, 12, 25, 544000000, time.UTC)
	for _, tc := range []struct {
		name string
		at   time.Time
		want time.Time
	}{
		{name: "reset before read", at: reset.Add(time.Minute)},
		{name: "reset at read", at: reset},
		{name: "reset after read", at: reset.Add(-time.Nanosecond), want: reset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			windows, err := quotaWindows([]byte(sample), tc.at)
			if err != nil || len(windows) != 1 {
				t.Fatal(windows, err)
			}
			teamuptest.CheckWorkerReportLimits(t, (&Adapter{}).ID(), windows)
			w := windows[0]
			if w.BucketID != "copilot" || w.Slot != "premium_interactions" || w.BucketLabel != "Premium requests" || w.Kind != "other" || w.WindowMinutes != 43200 || w.Source != "copilot.quota" || math.Abs(w.UsedPercent-4.4) > 1e-10 {
				t.Fatal(w)
			}
			if !w.ResetsAt.Equal(tc.want) {
				t.Fatalf("reset = %v, want %v", w.ResetsAt, tc.want)
			}
		})
	}
	at := reset.Add(time.Minute)
	const unlimited = `{"quotaSnapshots":{"chat":{"entitlementRequests":0,"isUnlimitedEntitlement":true,"resetDate":""}}}`
	if windows, err := quotaWindows([]byte(unlimited), at); err != nil || len(windows) != 0 {
		t.Fatal(windows, err)
	}
	const noEntitlement = `{"quotaSnapshots":{"premium_interactions":{"entitlementRequests":0,"isUnlimitedEntitlement":false,"remainingPercentage":100,"resetDate":"2026-11-29T14:12:25.544Z"}}}`
	if windows, err := quotaWindows([]byte(noEntitlement), at); err != nil || len(windows) != 0 {
		t.Fatalf("zero entitlement: windows=%+v, error=%v", windows, err)
	}
	const missingPercent = `{"quotaSnapshots":{"chat":{"entitlementRequests":200,"isUnlimitedEntitlement":false}}}`
	if _, err := quotaWindows([]byte(missingPercent), at); err == nil {
		t.Fatal("accepted a missing remaining percentage")
	}
	var buckets []string
	for i := range 9 {
		buckets = append(buckets, fmt.Sprintf(`"bucket%d":{"entitlementRequests":200,"isUnlimitedEntitlement":false,"remainingPercentage":95.6,"resetDate":"2026-11-29T14:12:25.544Z"}`, i))
	}
	oversized := `{"quotaSnapshots":{` + strings.Join(buckets, ",") + `}}`
	if _, err := quotaWindows([]byte(oversized), at); err == nil {
		t.Fatal("accepted more than eight reportable windows")
	}
}

func TestQuotaCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		done := make(chan struct{})
		events := make(chan adapter.Event, 5)
		failures := make(chan error, 5)
		calls := make(chan time.Time, 5)
		count := 0
		p := startQuota(done, func(ctx context.Context) ([]adapter.LimitWindow, error) {
			count++
			calls <- time.Now()
			if count == 3 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return nil, nil
		}, func(event adapter.Event) { events <- event }, func(err error) { failures <- err })
		defer func() {
			close(done)
			p.Wait()
		}()
		at := <-calls
		time.Sleep(10 * time.Second)
		p.Trigger()
		time.Sleep(20 * time.Second)
		p.Trigger()
		time.Sleep(29 * time.Second)
		synctest.Wait()
		if len(calls) != 0 {
			t.Fatal("read before 60 seconds")
		}
		time.Sleep(time.Second)
		if elapsed := (<-calls).Sub(at); elapsed != time.Minute {
			t.Fatal(elapsed)
		}
		time.Sleep(15 * time.Minute)
		readStarted := <-calls
		if elapsed := readStarted.Sub(at); elapsed != 16*time.Minute {
			t.Fatal(elapsed)
		}
		if err := <-failures; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if elapsed := time.Since(readStarted); elapsed != 15*time.Second {
			t.Fatalf("quota failure arrived after %v, want 15s", elapsed)
		}
		synctest.Wait()
		if len(events) != 2 || len(failures) != 0 {
			t.Fatal("timeout produced an event or repeated failure")
		}
	})
}
