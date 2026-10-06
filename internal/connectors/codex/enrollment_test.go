package codex

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestBootstrapStoppingRetriesOnlyDefinitePreIssuanceRefusals(t *testing.T) {
	for _, test := range []struct {
		name           string
		failure        error
		handle         string
		failures, want int
	}{
		{"stopping_then_success", &localAPIError{status: 503, code: "server_stopping"}, "", 2, 3},
		{"exhausted", &localAPIError{status: 503, code: "server_stopping"}, "", 10, 5},
		{"other_503", &localAPIError{status: 503, code: "other"}, "", 10, 1},
		{"transport_unknown", errors.New("lost response"), "", 10, 1},
		{"terminal", localroom.ErrNotEnrolled, "", 10, 1},
		{"handle_already_issued", &localAPIError{status: 503, code: "server_stopping"}, "ses", 10, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			_, _, err := bootstrapWithStoppingRetry(context.Background(), func(ctx context.Context) (*http.Client, bootstrapResponse, error) {
				calls++
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("setup has no deadline")
				}
				if calls <= test.failures {
					return nil, bootstrapResponse{SessionHandle: test.handle}, test.failure
				}
				return nil, bootstrapResponse{}, nil
			})
			if calls != test.want || (err == nil) != (calls > test.failures) {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestBootstrapStoppingWaitIsCancellableAndBudgetIsShared(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	_, _, err := bootstrapWithStoppingRetry(ctx, func(context.Context) (*http.Client, bootstrapResponse, error) {
		calls++
		cancel()
		return nil, bootstrapResponse{}, &localAPIError{status: 503, code: "server_stopping"}
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("cancel: calls=%d err=%v", calls, err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	calls = 0
	_, _, err = bootstrapWithStoppingRetry(ctx, func(context.Context) (*http.Client, bootstrapResponse, error) {
		calls++
		return nil, bootstrapResponse{}, &localAPIError{status: 503, code: "server_stopping"}
	})
	if !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
		t.Fatalf("budget reset: calls=%d err=%v", calls, err)
	}
}
