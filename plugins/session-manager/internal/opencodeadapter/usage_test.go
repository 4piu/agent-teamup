package opencodeadapter

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup/teamuptest"
)

func TestUsageReadings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		done := make(chan struct{})
		events := make(chan adapter.Event, 4)
		failures := make(chan error, 4)
		calls := make(chan time.Time, 4)
		used := 65.0
		reset := time.UnixMilli(1794727721000)
		var count int
		read := func(context.Context) (opencode.Usage, error) {
			count++
			calls <- time.Now()
			switch count {
			case 1:
				return opencode.Usage{Go: map[string]opencode.UsageMeter{
					"rolling": {Percent: new(float64), ResetsAt: reset},
					"weekly":  {Percent: &used, ResetsAt: reset},
					"monthly": {Percent: &used, ResetsAt: reset},
					"invalid": {ResetsAt: reset},
				}}, nil
			case 2:
				time.Sleep(3 * time.Second)
				return opencode.Usage{}, nil
			default:
				return opencode.Usage{}, errors.New("HTTP 503")
			}
		}
		p := startUsage(done, read, func(e adapter.Event) { events <- e }, func(e error) { failures <- e })
		defer func() {
			close(done)
			p.Wait()
		}()
		start := <-calls
		event := <-events
		if event.Kind != adapter.Limits || len(event.Windows) != 3 {
			t.Fatal(event)
		}
		teamuptest.CheckWorkerReportLimits(t, (&Adapter{}).ID(), event.Windows)
		want := []adapter.LimitWindow{
			{BucketID: "opencode-go", BucketLabel: "OpenCode Go", Slot: "rolling", Kind: "five_hour", WindowMinutes: 300, UsedPercent: 0, ResetsAt: reset.UTC(), ObservedAt: start.UTC(), Source: "opencode.usage"},
			{BucketID: "opencode-go", BucketLabel: "OpenCode Go", Slot: "weekly", Kind: "weekly", WindowMinutes: 10080, UsedPercent: used, ResetsAt: reset.UTC(), ObservedAt: start.UTC(), Source: "opencode.usage"},
			{BucketID: "opencode-go", BucketLabel: "OpenCode Go", Slot: "monthly", Kind: "other", WindowMinutes: 43200, UsedPercent: used, ResetsAt: reset.UTC(), ObservedAt: start.UTC(), Source: "opencode.usage"},
		}
		if !reflect.DeepEqual(event.Windows, want) {
			t.Fatalf("windows=%+v, want %+v", event.Windows, want)
		}
		time.Sleep(time.Minute)
		p.Trigger()
		if at := <-calls; at.Sub(start) != time.Minute {
			t.Fatal(at)
		}
		if e := <-events; e.Kind != adapter.Limits || len(e.Windows) != 0 {
			t.Fatal(e)
		}
		answeredAt := time.Now()
		if elapsed := (<-calls).Sub(answeredAt); elapsed != 5*time.Minute {
			t.Fatalf("periodic read started %v after the previous answer, want 5m", elapsed)
		}
		if err := <-failures; err.Error() != "HTTP 503" {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(events) != 0 {
			t.Fatal("failure published an observation")
		}
	})
}
