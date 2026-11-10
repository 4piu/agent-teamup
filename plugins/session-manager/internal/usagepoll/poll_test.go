package usagepoll

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestUsagePollReadyTurnsTimerTimeoutAndExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		done := make(chan struct{})
		calls := make(chan time.Time, 10)
		timeout := false
		p := Start(done, func(ctx context.Context) bool {
			calls <- time.Now()
			if timeout {
				<-ctx.Done()
			}
			return true
		})
		start := <-calls
		time.Sleep(4 * time.Minute)
		p.Trigger()
		if at := <-calls; at.Sub(start) != 4*time.Minute {
			t.Fatal(at)
		}
		time.Sleep(4 * time.Minute)
		synctest.Wait()
		select {
		case <-calls:
			t.Fatal("timer didn't restart after request")
		default:
		}
		time.Sleep(time.Minute)
		if at := <-calls; at.Sub(start) != 9*time.Minute {
			t.Fatal(at)
		}
		synctest.Wait()
		timeout = true
		p.Trigger()
		<-calls
		time.Sleep(Timeout)
		synctest.Wait()
		timeout = false
		p.Trigger()
		<-calls
		close(done)
		p.Wait()
		time.Sleep(2 * Interval)
		select {
		case <-calls:
			t.Fatal("read after exit")
		default:
		}
	})
}

func TestUsagePollDisabledAndNewProcessStartsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		done := make(chan struct{})
		count := 0
		p := Start(done, func(context.Context) bool { count++; return false })
		p.Wait()
		p.Trigger()
		time.Sleep(2 * Interval)
		if count != 1 {
			t.Fatal(count)
		}
		p = Start(done, func(context.Context) bool { count++; return false })
		p.Wait()
		close(done)
		if count != 2 {
			t.Fatal(count)
		}
	})
}

func TestUsagePollTurnsDuringReadAreNotLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		done := make(chan struct{})
		started := make(chan struct{})
		release := make(chan struct{})
		count := 0
		p := Start(done, func(context.Context) bool {
			count++
			if count == 1 {
				close(started)
				<-release
			}
			return true
		})
		<-started
		p.Trigger()
		p.Trigger()
		close(release)
		synctest.Wait()
		if count != 3 {
			t.Fatal(count)
		}
		close(done)
		p.Wait()
	})
}
