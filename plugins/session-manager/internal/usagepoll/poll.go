// Package usagepoll schedules model-free usage reads for one native process.
package usagepoll

import (
	"context"
	"sync"
	"time"
)

const Interval = 5 * time.Minute
const Timeout = 10 * time.Second

type Cadence struct {
	Interval, Timeout, MinSpacing time.Duration
	IntervalAfterAnswer           bool
}

// Poller serializes reads without blocking native stdout. Without minimum
// spacing each trigger gets a read. With spacing, queued triggers share a read.
type Poller struct {
	mu       sync.Mutex
	pending  []func(context.Context)
	cadence  Cadence
	wake     chan struct{}
	finished chan struct{}
}

// Start preserves the default cadence measured from the start of each request.
func Start(done <-chan struct{}, read func(context.Context) bool) *Poller {
	return StartWith(done, Cadence{Interval: Interval, Timeout: Timeout}, read)
}

func StartWith(done <-chan struct{}, cadence Cadence, read func(context.Context) bool) *Poller {
	p := &Poller{cadence: cadence, wake: make(chan struct{}, 1), finished: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-done:
			cancel()
		case <-ctx.Done():
		}
	}()
	go func() {
		defer close(p.finished)
		defer cancel()
		p.run(ctx, done, read)
	}()
	return p
}

func (p *Poller) run(ctx context.Context, done <-chan struct{}, read func(context.Context) bool) {
	var lastStart, periodic time.Time
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-done:
			return
		default:
		}
		now := time.Now()
		p.mu.Lock()
		next := periodic
		if len(p.pending) > 0 {
			next = lastStart.Add(p.cadence.MinSpacing)
		}
		if now.Before(next) {
			p.mu.Unlock()
			timer.Reset(next.Sub(now))
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
			case <-timer.C:
			}
			continue
		}
		var immediate func(context.Context)
		if !lastStart.IsZero() && len(p.pending) > 0 {
			immediate = p.pending[0]
			p.pending[0] = nil
			p.pending = p.pending[1:]
		}
		p.mu.Unlock()

		lastStart = now
		request, stop := context.WithTimeout(ctx, p.cadence.Timeout)
		keep := true
		if immediate == nil {
			keep = read(request)
		} else {
			immediate(request)
		}
		stop()
		if !keep {
			return
		}
		if p.cadence.IntervalAfterAnswer {
			now = time.Now()
		}
		periodic = now.Add(p.cadence.Interval)
	}
}

func (p *Poller) Trigger() {
	if p != nil {
		p.enqueue(nil)
	}
}

// Request runs an execution-end read which must finish before the caller can
// classify the execution. It shares the periodic reader and resets its timer.
func (p *Poller) Request(ctx context.Context, read func(context.Context)) {
	answered := make(chan struct{})
	p.enqueue(func(request context.Context) {
		defer close(answered)
		if ctx.Err() == nil {
			read(request)
		}
	})
	select {
	case <-answered:
	case <-p.finished:
	case <-ctx.Done():
	}
}

func (p *Poller) enqueue(read func(context.Context)) {
	p.mu.Lock()
	if p.cadence.MinSpacing == 0 || len(p.pending) == 0 {
		p.pending = append(p.pending, read)
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *Poller) Wait() { <-p.finished }
