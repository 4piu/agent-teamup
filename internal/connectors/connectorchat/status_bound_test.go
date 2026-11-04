package connectorchat

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func shortStatusBounds(t *testing.T, connect, reads time.Duration) *bytes.Buffer {
	t.Helper()
	oldConnect, oldReads, oldDiagnostics := StatusConnectWait, StatusReadBudget, StatusDiagnostics
	diagnostics := &bytes.Buffer{}
	StatusConnectWait, StatusReadBudget, StatusDiagnostics = connect, reads, diagnostics
	t.Cleanup(func() { StatusConnectWait, StatusReadBudget, StatusDiagnostics = oldConnect, oldReads, oldDiagnostics })
	return diagnostics
}

func statusText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if result == nil || !result.IsError || len(result.Content) != 1 {
		t.Fatalf("result = %+v", result)
	}
	return result.Content[0].(*mcp.TextContent).Text
}

// B-1, B-2: a read that never answers ends at the read budget, not the whole bound.
func TestRunStatusEndsAHungReadAtTheReadBudget(t *testing.T) {
	diagnostics := shortStatusBounds(t, 5*time.Second, 100*time.Millisecond)
	start := time.Now()
	result, _, err := RunStatus(context.Background(), func(ctx context.Context, bound *StatusBound) (*mcp.CallToolResult, any, error) {
		bound.Reads()
		<-ctx.Done()
		return nil, nil, ctx.Err()
	})
	if err != nil || statusText(t, result) != StatusUnreachable {
		t.Fatalf("answer = %+v, %v", result, err)
	}
	if elapsed := time.Since(start); elapsed < 90*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("answered after %v, want about the read budget", elapsed)
	}
	if !strings.Contains(diagnostics.String(), "context canceled") {
		t.Fatalf("diagnostics = %q", diagnostics.String())
	}
}

// B-1: a connection wait that never ends is cut at the overall bound.
func TestRunStatusEndsAHungConnectionAtTheOverallBound(t *testing.T) {
	shortStatusBounds(t, 150*time.Millisecond, 100*time.Millisecond)
	start := time.Now()
	result, _, err := RunStatus(context.Background(), func(ctx context.Context, bound *StatusBound) (*mcp.CallToolResult, any, error) {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	})
	if err != nil || statusText(t, result) != StatusUnreachable {
		t.Fatalf("answer = %+v, %v", result, err)
	}
	if elapsed := time.Since(start); elapsed < 240*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("answered after %v, want about connect wait + read budget", elapsed)
	}
}

// The read budget starts when the connection wait ends and never extends the bound.
func TestRunStatusReadBudgetNeverExtendsTheBound(t *testing.T) {
	shortStatusBounds(t, 100*time.Millisecond, 300*time.Millisecond)
	start := time.Now()
	result, _, _ := RunStatus(context.Background(), func(ctx context.Context, bound *StatusBound) (*mcp.CallToolResult, any, error) {
		// The connection wait takes 250 ms; a fresh read budget would end at 550 ms.
		time.Sleep(250 * time.Millisecond)
		bound.Reads()
		<-ctx.Done()
		return nil, nil, ctx.Err()
	})
	_ = statusText(t, result)
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("answered after %v, want by the overall bound of 400 ms", elapsed)
	}
}

// A caller deadline that ends sooner ends the call with its own error.
func TestRunStatusCallerDeadlineEndsItSooner(t *testing.T) {
	shortStatusBounds(t, 5*time.Second, 5*time.Second)
	caller, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	result, _, err := RunStatus(caller, func(ctx context.Context, bound *StatusBound) (*mcp.CallToolResult, any, error) {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	})
	if result != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("answer = %+v, %v", result, err)
	}
}

// A call that answers in time, or fails for another reason, is untouched.
func TestRunStatusLeavesOrdinaryOutcomesAlone(t *testing.T) {
	shortStatusBounds(t, time.Second, time.Second)
	want := &mcp.CallToolResult{}
	got, value, err := RunStatus(context.Background(), func(context.Context, *StatusBound) (*mcp.CallToolResult, string, error) {
		return want, "v", nil
	})
	if got != want || value != "v" || err != nil {
		t.Fatalf("got %+v %v %v", got, value, err)
	}
	failure := errors.New("not attached")
	if _, _, err := RunStatus(context.Background(), func(context.Context, *StatusBound) (*mcp.CallToolResult, any, error) {
		return nil, nil, failure
	}); !errors.Is(err, failure) {
		t.Fatalf("err = %v", err)
	}
}

type statusConnectionWait struct{ delay time.Duration }

func (w statusConnectionWait) WaitConnected(ctx context.Context) error {
	select {
	case <-time.After(w.delay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// The read budget begins after connection, and subsequent checks cannot renew it.
func TestStatusConnectionWaitThenOneSharedReadBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		result, _, err := RunStatus(context.Background(), func(ctx context.Context, bound *StatusBound) (*mcp.CallToolResult, any, error) {
			if err := bound.Connected(ctx, statusConnectionWait{20 * time.Second}); err != nil {
				return nil, nil, err
			}
			time.Sleep(5 * time.Second)
			if err := bound.Connected(ctx, statusConnectionWait{}); err != nil {
				return nil, nil, err
			}
			<-ctx.Done()
			return nil, nil, ctx.Err()
		})
		if err != nil || statusText(t, result) != StatusUnreachable || time.Since(start) != 30*time.Second {
			t.Fatalf("elapsed=%v, result=%+v, error=%v", time.Since(start), result, err)
		}
	})
}
