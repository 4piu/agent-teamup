package claudeadapter

import (
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"sync"
	"testing"
	"time"
)

func TestUsageWarnClaudeMergesSlotsAcrossSourcesAndKeepsTheirDates(t *testing.T) {
	u := &usageWindows{}
	at := time.Now().UTC()
	var got []adapter.Event
	publish := func(e adapter.Event) { got = append(got, e) }
	u.publish([]claude.UsageWindow{{Slot: "five_hour", WindowMinutes: 300, UsedPercent: 42, Source: "claude.get_usage", ObservedAt: at}, {Slot: "seven_day", WindowMinutes: 10080, UsedPercent: 85, Source: "claude.get_usage", ObservedAt: at}}, publish)
	u.publish([]claude.UsageWindow{{Slot: "five_hour", WindowMinutes: 300, UsedPercent: 60, Source: "claude.stream", ObservedAt: at.Add(time.Minute)}}, publish)
	u.publish(nil, publish)
	if len(got) != 2 || len(got[1].Windows) != 2 {
		t.Fatal(got)
	}
	for _, e := range got {
		if e.Kind != adapter.Limits {
			t.Fatal(e)
		}
	}
	a, b := got[1].Windows[0], got[1].Windows[1]
	if a.UsedPercent != 60 || a.Source != "claude.stream" || b.UsedPercent != 85 || b.Source != "claude.get_usage" || !b.ObservedAt.Equal(at) {
		t.Fatal(a, b)
	}
	// A delayed control callback cannot overwrite a stream reading received later.
	u.publish([]claude.UsageWindow{{Slot: "five_hour", WindowMinutes: 300, UsedPercent: 42, ObservedAt: at, Source: "claude.get_usage"}}, publish)
	if got[2].Windows[0].UsedPercent != 60 || got[0].Windows[0].UsedPercent != 42 {
		t.Fatal(got)
	}
}

func TestUsageWarnClaudeConcurrentCallbacksPublishWholeSets(t *testing.T) {
	u := &usageWindows{}
	var wg sync.WaitGroup
	count := 0
	publish := func(e adapter.Event) {
		count++
		if e.Kind != adapter.Limits || len(e.Windows) == 0 {
			t.Error(e)
		}
	}
	for i := 0; i < 50; i++ {
		wg.Go(func() {
			u.publish([]claude.UsageWindow{{Slot: "five_hour", WindowMinutes: 300, UsedPercent: 42, ObservedAt: time.Now().UTC(), Source: "claude.get_usage"}}, publish)
		})
	}
	wg.Wait()
	if count != 50 {
		t.Fatal(count)
	}
}
