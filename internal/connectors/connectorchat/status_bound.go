package connectorchat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A status call answers within StatusConnectWait + StatusReadBudget of
// arriving (connector.md §2): the wait for the connection comes first, then
// every room read the call makes shares one read budget. They are documented
// internal bounds, not settings; they bound a fault, not normal use.
var (
	StatusConnectWait = 30 * time.Second
	StatusReadBudget  = 10 * time.Second
)

// StatusDiagnostics receives the raw cause of an expired status call.
var StatusDiagnostics io.Writer = os.Stderr

// StatusUnreachable is the tool error an expired status call answers.
const StatusUnreachable = "The room isn't reachable right now. Try again."

var errStatusExpired = errors.New("status call bound passed")

// StatusBound is one status call's deadline. Reads tightens it to the read
// budget once the connection wait is over; it never extends it.
type StatusBound struct {
	mu     sync.Mutex
	cancel context.CancelCauseFunc
	timer  *time.Timer
	end    time.Time
}

// Reads starts the shared read budget: the call ends no later than
// StatusReadBudget from now, or at its overall end when that is sooner.
func (bound *StatusBound) Reads() {
	bound.mu.Lock()
	defer bound.mu.Unlock()
	next := time.Now().Add(StatusReadBudget)
	if next.Before(bound.end) {
		bound.end = next
		bound.timer.Reset(StatusReadBudget)
	}
}

// Connected waits for the connection actor, then starts the shared read budget
// before EnsureConnected performs its project check. Lightweight room doubles
// without a connection actor need no wait. Production rooms expose WaitConnected.
func (bound *StatusBound) Connected(ctx context.Context, room any) error {
	if waiting, ok := room.(interface{ WaitConnected(context.Context) error }); ok {
		if err := waiting.WaitConnected(ctx); err != nil {
			return err
		}
	}
	bound.Reads()
	return ctx.Err()
}

// RunStatus runs one status handler under the bound. The handler calls Reads
// after it has waited for the connection. When the bound passes, the handler's
// room requests are cancelled and the call answers the tool error
// StatusUnreachable; the raw cause goes to StatusDiagnostics only. A caller
// deadline that ends sooner ends the call sooner, with its own error.
func RunStatus[T any](ctx context.Context, run func(ctx context.Context, bound *StatusBound) (*mcp.CallToolResult, T, error)) (*mcp.CallToolResult, T, error) {
	total := StatusConnectWait + StatusReadBudget
	bounded, cancel := context.WithCancelCause(ctx)
	bound := &StatusBound{cancel: cancel, end: time.Now().Add(total)}
	bound.timer = time.AfterFunc(total, func() { cancel(errStatusExpired) })
	defer func() {
		bound.timer.Stop()
		cancel(nil)
	}()
	result, value, err := run(bounded, bound)
	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(bounded), errStatusExpired) {
		if StatusDiagnostics != nil {
			_, _ = fmt.Fprintf(StatusDiagnostics, "teamup: status call passed its bound: %s\n", strings.Join(strings.Fields(err.Error()), " "))
		}
		var zero T
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: StatusUnreachable}}}, zero, nil
	}
	return result, value, err
}
