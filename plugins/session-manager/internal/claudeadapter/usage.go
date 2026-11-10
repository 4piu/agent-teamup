package claudeadapter

import (
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"sync"
)

// Stream and control answers can arrive concurrently. Publish while locked so
// an older callback cannot overwrite a newer full set at the worker actor.
type usageWindows struct {
	mu    sync.Mutex
	slots map[string]adapter.LimitWindow
}

func (u *usageWindows) publish(ws []claude.UsageWindow, publish func(adapter.Event)) {
	if len(ws) == 0 {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.slots == nil {
		u.slots = map[string]adapter.LimitWindow{}
	}
	for _, w := range ws {
		if old, ok := u.slots[w.Slot]; ok && old.ObservedAt.After(w.ObservedAt) {
			continue
		}
		kind := "other"
		switch w.WindowMinutes {
		case 300:
			kind = "five_hour"
		case 10080:
			kind = "weekly"
		}
		u.slots[w.Slot] = adapter.LimitWindow{BucketID: "claude", Slot: w.Slot, Kind: kind, WindowMinutes: w.WindowMinutes, UsedPercent: w.UsedPercent, ResetsAt: w.ResetsAt, ObservedAt: w.ObservedAt, Source: w.Source}
	}
	out := make([]adapter.LimitWindow, 0, len(u.slots))
	for _, slot := range []string{"five_hour", "seven_day"} {
		if w, ok := u.slots[slot]; ok {
			out = append(out, w)
		}
	}
	publish(adapter.Event{Kind: adapter.Limits, Windows: out})
}
