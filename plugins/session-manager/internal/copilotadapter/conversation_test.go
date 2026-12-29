package copilotadapter

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestConversationCopilotAcceptsNextInputAfterLocalReply(t *testing.T) {
	const text = "Session ready."
	t.Setenv("COPILOT_ADAPTER_FIXTURE_REPLY", text)
	app, events, subject := startedAdapter(t, false)
	result, err := app.Send(t.Context(), subject, "/session")
	if err != nil || result.Outcome != "done" || result.Reply == nil || *result.Reply != text {
		t.Fatalf("local command = %+v, %v", result, err)
	}
	result, err = app.Send(t.Context(), subject, "Follow-up")
	if err != nil || result.Outcome != "sent" || result.Reply != nil {
		t.Fatalf("immediate follow-up = %+v, %v", result, err)
	}
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for ended := 0; ended < 2; {
		select {
		case e := <-events:
			if e.Kind == adapter.Idle {
				ended++
			}
		case <-timer.C:
			t.Fatalf("observed %d completed turns, want two", ended)
		}
	}
}

func TestConversationCopilotReturnsDoneWhenLogSettleWouldMissHostDeadline(t *testing.T) {
	original := logSettle
	logSettle = 2 * time.Second
	t.Cleanup(func() { logSettle = original })
	const text = "Session ready."
	t.Setenv("COPILOT_ADAPTER_FIXTURE_REPLY", text)
	app, _, subject := startedAdapter(t, false)

	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	result, err := app.Send(ctx, subject, "/session")
	if err != nil || result.Outcome != "done" || result.Reply == nil || *result.Reply != text || ctx.Err() != nil {
		t.Fatalf("local command before deadline = %+v, %v (context %v)", result, err, ctx.Err())
	}
	result, err = app.Send(t.Context(), subject, "Follow-up")
	if err != nil || result.Outcome != "sent" {
		t.Fatalf("immediate follow-up = %+v, %v", result, err)
	}
}

func TestConversationCopilotStalledLogFallsBackBeforeHostDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app := &Adapter{}
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		time.Sleep(4 * time.Second)
		started := make(chan struct{})
		release := make(chan struct{})
		defer close(release)
		got := app.judgeDirectTurn(ctx, "local-command", func() adapter.Event {
			close(started)
			<-release
			return adapter.Event{Kind: adapter.Limited}
		})
		select {
		case <-started:
		default:
			t.Fatal("the log read never started")
		}
		if ctx.Err() != nil || got.Kind != adapter.Idle || got.TraceNote != unreadableLogNote || got.RequestID != "local-command" {
			t.Fatalf("log fallback = %+v, host context = %v", got, ctx.Err())
		}
		next := app.judgeDirectTurn(ctx, "next-command", func() adapter.Event {
			t.Error("a second log read started while the first was stalled")
			return adapter.Event{}
		})
		if next.Kind != adapter.Idle || next.RequestID != "next-command" {
			t.Fatalf("next log fallback = %+v", next)
		}
	})
}

func TestConversationCopilotStalledLogPreservesHostReplyTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app := &Adapter{}
		ctx, cancel := context.WithTimeout(t.Context(), 1400*time.Millisecond)
		defer cancel()
		started := make(chan struct{})
		release := make(chan struct{})
		defer close(release)

		start := time.Now()
		got := app.judgeDirectTurn(ctx, "local-command", func() adapter.Event {
			close(started)
			<-release
			return adapter.Event{Kind: adapter.Limited}
		})
		select {
		case <-started:
		default:
			t.Fatal("the log read never started")
		}
		if got.Kind != adapter.Idle || got.TraceNote != unreadableLogNote || got.RequestID != "local-command" {
			t.Fatalf("log fallback = %+v", got)
		}
		if elapsed := time.Since(start); elapsed != 400*time.Millisecond {
			t.Fatalf("fallback took %v, want 400ms to leave 1s for the host reply", elapsed)
		}
	})
}
