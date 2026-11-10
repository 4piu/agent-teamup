// Package usagepoll schedules model-free usage reads for one native process.
package usagepoll

import (
	"context"
	"sync"
	"time"
)

const Interval = 5 * time.Minute
const Timeout = 10 * time.Second

// Poller serializes reads without blocking native stdout. Every turn gets a
// read; the idle timer restarts at each request, not at its answer.
type Poller struct {
	mu       sync.Mutex
	pending  int
	wake     chan struct{}
	finished chan struct{}
}

// Start reads immediately, then after each Trigger and idle interval. Returning
// false disables reads for this process. A process exit cancels an ongoing read.
func Start(done <-chan struct{}, read func(context.Context) bool) *Poller {
	p := &Poller{wake: make(chan struct{}, 1), finished: make(chan struct{})}
	go func() {
		defer close(p.finished)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			select {
			case <-done:
				cancel()
			case <-ctx.Done():
			}
		}()
		timer := time.NewTimer(Interval)
		defer timer.Stop()
	requests:
		for {
			select {
			case <-done:
				return
			default:
			}
			if ctx.Err() != nil {
				return
			}
			timer.Reset(Interval)
			request, stop := context.WithTimeout(ctx, Timeout)
			keep := read(request)
			stop()
			if !keep {
				return
			}
			for {
				if ctx.Err() != nil {
					return
				}
				p.mu.Lock()
				next := p.pending > 0
				if next {
					p.pending--
				}
				p.mu.Unlock()
				if next {
					continue requests
				}
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
					continue requests
				case <-p.wake:
				}
			}
		}
	}()
	return p
}

func (p *Poller) Trigger() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.pending++
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *Poller) Wait() { <-p.finished }
