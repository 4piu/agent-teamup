package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type blockingClaimClient struct {
	*fakeClient
	blocked chan struct{}
	claims  int
}

func (client *blockingClaimClient) Claim(ctx context.Context) (*teamup.Command, error) {
	client.claims++
	if client.claims == 3 {
		close(client.blocked)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return client.fakeClient.Claim(ctx)
}

func TestFatalHandlerCancelsPeersWhileClaimIsBlocked(t *testing.T) {
	client := &blockingClaimClient{fakeClient: &fakeClient{commands: []teamup.Command{{ID: "fatal"}, {ID: "peer"}}}, blocked: make(chan struct{})}
	peerStopped := make(chan struct{})
	peerStarted := make(chan struct{})
	handler := handlerFunc(func(ctx context.Context, command teamup.Command) Outcome {
		if command.ID == "fatal" {
			select {
			case <-peerStarted:
			case <-ctx.Done():
			}
			select {
			case <-client.blocked:
			case <-ctx.Done():
			}
			return Outcome{Fatal: errors.New("terminal persistence failed")}
		}
		close(peerStarted)
		<-ctx.Done()
		close(peerStopped)
		return Outcome{Terminal: "failed", Code: "cancelled", Summary: "service stopped"}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := Run(ctx, client, handler, client, Options{HeartbeatInterval: time.Second, ClaimInterval: 10 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "terminal persistence failed") {
		t.Fatalf("fatal result=%v", err)
	}
	select {
	case <-peerStopped:
	default:
		t.Fatal("fatal handler did not cancel and join its peer")
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.reports) != 0 {
		t.Fatalf("reported after fatal cancellation: %v", client.reports)
	}
}

func TestHeartbeatCancelsBackgroundBeforeHandlerCleanupIsJoined(t *testing.T) {
	client := &fakeClient{command: &teamup.Command{ID: "slow"}, failPublishAfter: 2}
	backgroundCtx, stopBackground := context.WithCancel(context.Background())
	defer stopBackground()
	joined := make(chan struct{})
	handler := handlerFunc(func(ctx context.Context, _ teamup.Command) Outcome {
		<-ctx.Done()
		<-backgroundCtx.Done()
		close(joined)
		return Outcome{Terminal: "failed", Code: "cancelled", Summary: "service lost"}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := Run(ctx, client, handler, client, Options{HeartbeatInterval: 100 * time.Millisecond, ClaimInterval: 10 * time.Millisecond, OnStopping: stopBackground})
	if err == nil || !strings.Contains(err.Error(), "heartbeat") {
		t.Fatalf("heartbeat result=%v", err)
	}
	select {
	case <-joined:
	default:
		t.Fatal("handler cleanup did not observe background cancellation")
	}
}

func TestSlowCommandDoesNotBlockUnrelatedCommandAndCancellationJoinsWork(t *testing.T) {
	client := &fakeClient{commands: []teamup.Command{{ID: "slow"}, {ID: "query"}, {ID: "other-control"}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, stopped := make(chan struct{}), make(chan struct{})
	var callsMu sync.Mutex
	calls := map[string]int{}
	handler := handlerFunc(func(ctx context.Context, command teamup.Command) Outcome {
		callsMu.Lock()
		calls[command.ID]++
		callsMu.Unlock()
		if command.ID == "slow" {
			close(started)
			<-ctx.Done()
			close(stopped)
			return Outcome{Terminal: "outcome_unknown", Code: "shutdown", Summary: "cancelled native work"}
		}
		return Outcome{Terminal: "succeeded", Result: map[string]string{"command": command.ID}}
	})
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, client, handler, client, Options{HeartbeatInterval: 100 * time.Millisecond, ClaimInterval: 10 * time.Millisecond})
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("slow command did not start")
	}
	deadline := time.Now().Add(time.Second)
	for {
		client.mu.Lock()
		reports := append([]string(nil), client.reports...)
		client.mu.Unlock()
		if len(reports) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("unrelated controls stalled: reports=%v", reports)
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-stopped:
		t.Fatal("slow command stopped before service cancellation")
	default:
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("service failed to join cancellation")
	}
	select {
	case <-stopped:
	default:
		t.Fatal("service returned before owned handler exited")
	}
	callsMu.Lock()
	defer callsMu.Unlock()
	for _, id := range []string{"slow", "query", "other-control"} {
		if calls[id] != 1 {
			t.Fatalf("handler executions=%v", calls)
		}
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	// Commands with no journal still get a durable tuple before their first
	// send (B5 R5), so both reported outcomes settle.
	if len(client.reports) != 2 || len(client.settled) != 2 {
		t.Fatalf("cancelled handler reported stale outcome: reports=%v settled=%v", client.reports, client.settled)
	}
}

func TestHeartbeatLossCancelsInFlightHandlerWithoutStaleReport(t *testing.T) {
	client := &fakeClient{command: &teamup.Command{ID: "slow"}, failPublishAfter: 2}
	stopped := make(chan struct{})
	handler := handlerFunc(func(ctx context.Context, _ teamup.Command) Outcome {
		<-ctx.Done()
		close(stopped)
		return Outcome{Terminal: "outcome_unknown", Code: "session_lost", Summary: "native result retained privately"}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := Run(ctx, client, handler, client, Options{HeartbeatInterval: 100 * time.Millisecond, ClaimInterval: 10 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "heartbeat") {
		t.Fatalf("lost heartbeat error=%v", err)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("heartbeat loss did not cancel/join handler")
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.reports) != 0 || len(client.settled) != 0 {
		t.Fatalf("lost service fabricated a report: %v %v", client.reports, client.settled)
	}
}
