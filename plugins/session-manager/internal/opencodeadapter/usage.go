package opencodeadapter

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/usagepoll"
)

const usageReadTimeout = 5 * time.Second

type usageReader struct {
	*usagepoll.Poller
	read    func(context.Context) (opencode.Usage, error)
	failure func(error)
}

func startUsage(done <-chan struct{}, read func(context.Context) (opencode.Usage, error), publish func(adapter.Event), failure func(error)) *usageReader {
	fetch := func(ctx context.Context) (opencode.Usage, error) {
		usage, err := read(ctx)
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			if failure != nil && ctx.Err() != context.Canceled {
				var transport *url.Error
				if errors.As(err, &transport) {
					failure(transport.Err)
				} else {
					failure(err)
				}
			}
			return opencode.Usage{}, err
		}
		publish(adapter.Event{Kind: adapter.Limits, Windows: usageWindows(usage, time.Now().UTC())})
		return usage, nil
	}
	cadence := usagepoll.Cadence{Interval: 5 * time.Minute, Timeout: usageReadTimeout, IntervalAfterAnswer: true}
	p := usagepoll.StartWith(done, cadence, func(ctx context.Context) bool {
		fetch(ctx)
		return true
	})
	return &usageReader{Poller: p, read: fetch, failure: failure}
}

func (r *usageReader) afterRefusal() (opencode.Usage, error) {
	ctx, cancel := context.WithTimeout(context.Background(), usageReadTimeout)
	defer cancel()
	type answer struct {
		usage opencode.Usage
		err   error
	}
	result := make(chan answer, 1)
	r.Request(ctx, func(request context.Context) {
		deadline, _ := ctx.Deadline()
		readCtx, stop := context.WithDeadline(request, deadline)
		defer stop()
		usage, err := r.read(readCtx)
		result <- answer{usage, err}
	})
	select {
	case got := <-result:
		return got.usage, got.err
	default:
		if ctx.Err() != nil {
			if r.failure != nil {
				r.failure(ctx.Err())
			}
			return opencode.Usage{}, ctx.Err()
		}
		return opencode.Usage{}, context.Canceled
	}
}

func usageWindows(usage opencode.Usage, at time.Time) []adapter.LimitWindow {
	var windows []adapter.LimitWindow
	for _, slot := range []string{"rolling", "weekly", "monthly"} {
		meter := usage.Go[slot]
		if meter.Percent == nil || meter.ResetsAt.IsZero() {
			continue
		}
		w := adapter.LimitWindow{
			BucketID: "opencode-go", BucketLabel: "OpenCode Go", Slot: slot, Kind: "other", WindowMinutes: 43200,
			UsedPercent: min(100, max(0, *meter.Percent)), ResetsAt: meter.ResetsAt.UTC(),
			ObservedAt: at, Source: "opencode.usage",
		}
		switch slot {
		case "rolling":
			w.Kind, w.WindowMinutes = "five_hour", 300
		case "weekly":
			w.Kind, w.WindowMinutes = "weekly", 10080
		}
		windows = append(windows, w)
	}
	return windows
}
