package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type fakeClient struct {
	mu               sync.Mutex
	command          *teamup.Command
	publishes        int
	reports          []string
	failPublishAfter int
}

func (client *fakeClient) Publish(_ context.Context, ready bool, operations []teamup.PublishedOperation) error {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.publishes++
	if !ready || len(operations) != 5 {
		return errors.New("bad catalog")
	}
	if client.failPublishAfter > 0 && client.publishes >= client.failPublishAfter {
		return errors.New("heartbeat failed")
	}
	return nil
}
func (client *fakeClient) Claim(context.Context) (*teamup.Command, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	command := client.command
	client.command = nil
	return command, nil
}
func (client *fakeClient) ReportSuccess(_ context.Context, id string, _ any) error {
	client.record("succeeded:" + id)
	return nil
}
func (client *fakeClient) ReportFailure(_ context.Context, id, _, _ string) error {
	client.record("failed:" + id)
	return nil
}
func (client *fakeClient) ReportUnknown(_ context.Context, id, _, _ string) error {
	client.record("outcome_unknown:" + id)
	return nil
}
func (client *fakeClient) record(value string) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.reports = append(client.reports, value)
}

type handlerFunc func(context.Context, teamup.Command) Outcome

func (function handlerFunc) Handle(ctx context.Context, command teamup.Command) Outcome {
	return function(ctx, command)
}

func TestRunHeartbeatsDuringOneLongCommandAndReports(t *testing.T) {
	client := &fakeClient{command: &teamup.Command{ID: "cmd_0123456789abcdefghjkmnpqrs"}}
	ctx, cancel := context.WithCancel(context.Background())
	handler := handlerFunc(func(context.Context, teamup.Command) Outcome {
		time.Sleep(350 * time.Millisecond)
		return Outcome{Terminal: "succeeded", Result: map[string]bool{"ok": true}}
	})
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, client, handler, Options{HeartbeatInterval: 100 * time.Millisecond, ClaimInterval: 10 * time.Millisecond})
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		client.mu.Lock()
		reported := len(client.reports) == 1
		publishes := client.publishes
		client.mu.Unlock()
		if reported {
			if publishes < 3 {
				t.Fatalf("only %d publishes during long command", publishes)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("command was not reported")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestReportMapsAllTerminalKinds(t *testing.T) {
	client := &fakeClient{}
	ctx := context.Background()
	for _, outcome := range []Outcome{
		{Terminal: "succeeded", Result: struct{}{}},
		{Terminal: "failed", Code: "definite", Summary: "no effect"},
		{Terminal: "outcome_unknown", Code: "lost", Summary: "effect uncertain"},
	} {
		if err := report(ctx, client, "cmd_0123456789abcdefghjkmnpqrs", outcome); err != nil {
			t.Fatal(err)
		}
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.reports) != 3 || client.reports[0][:9] != "succeeded" || client.reports[1][:6] != "failed" || client.reports[2][:15] != "outcome_unknown" {
		t.Fatalf("reports=%#v", client.reports)
	}
}

func TestRunSurfacesHeartbeatFailure(t *testing.T) {
	client := &fakeClient{failPublishAfter: 2}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := Run(ctx, client, handlerFunc(func(context.Context, teamup.Command) Outcome { return Outcome{} }), Options{HeartbeatInterval: 100 * time.Millisecond, ClaimInterval: 200 * time.Millisecond})
	if err == nil {
		t.Fatal("heartbeat failure was hidden")
	}
}

func TestInvalidOutcomeIsNotReported(t *testing.T) {
	client := &fakeClient{}
	if err := report(context.Background(), client, "cmd", Outcome{Terminal: "failed"}); err == nil {
		t.Fatal("invalid outcome accepted")
	}
	if len(client.reports) != 0 {
		t.Fatalf("reports=%#v", client.reports)
	}
}

func TestCancellationDuringCommandDoesNotAttemptStaleReport(t *testing.T) {
	client := &fakeClient{command: &teamup.Command{ID: "cmd_0123456789abcdefghjkmnpqrs"}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	handler := handlerFunc(func(ctx context.Context, _ teamup.Command) Outcome {
		cancel()
		<-ctx.Done()
		return Outcome{Terminal: "outcome_unknown", Code: "shutdown", Summary: "service is stopping"}
	})
	go func() {
		done <- Run(ctx, client, handler, Options{HeartbeatInterval: 100 * time.Millisecond, ClaimInterval: 10 * time.Millisecond})
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.reports) != 0 {
		t.Fatalf("reported through cancelled session: %#v", client.reports)
	}
}
