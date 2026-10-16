package localroom

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestBootstrapStoppingRetriesOnlyDefinitePreIssuanceRefusals(t *testing.T) {
	for _, test := range []struct {
		name           string
		failure        error
		handle         string
		failures, want int
	}{
		{"stopping_then_success", &apiError{status: 503, code: "server_stopping"}, "", 2, 3},
		{"exhausted", &apiError{status: 503, code: "server_stopping"}, "", 10, 5},
		{"other_503", &apiError{status: 503, code: "other"}, "", 10, 1},
		{"transport_unknown", errors.New("lost response"), "", 10, 1},
		{"terminal", ErrNotEnrolled, "", 10, 1},
		{"handle_already_issued", &apiError{status: 503, code: "server_stopping"}, "ses", 10, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			_, _, err := bootstrapWithStoppingRetry(context.Background(), func(ctx context.Context) (*http.Client, connectorchat.BootstrapResponse, error) {
				calls++
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("setup has no deadline")
				}
				if calls <= test.failures {
					return nil, connectorchat.BootstrapResponse{SessionHandle: test.handle}, test.failure
				}
				return nil, connectorchat.BootstrapResponse{}, nil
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
	_, _, err := bootstrapWithStoppingRetry(ctx, func(context.Context) (*http.Client, connectorchat.BootstrapResponse, error) {
		calls++
		cancel()
		return nil, connectorchat.BootstrapResponse{}, &apiError{status: 503, code: "server_stopping"}
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("cancel: calls=%d err=%v", calls, err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	calls = 0
	_, _, err = bootstrapWithStoppingRetry(ctx, func(context.Context) (*http.Client, connectorchat.BootstrapResponse, error) {
		calls++
		return nil, connectorchat.BootstrapResponse{}, &apiError{status: 503, code: "server_stopping"}
	})
	if !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
		t.Fatalf("budget reset: calls=%d err=%v", calls, err)
	}
}

func TestBootstrapRetryOptInNeverRetriesAfterIssuance(t *testing.T) {
	for _, test := range []struct {
		name, failingPath string
		enabled, succeeds bool
		wantBootstraps    int
	}{
		{"opt_in", "/v1/sessions/agent", true, true, 2},
		{"default_unchanged", "/v1/sessions/agent", false, false, 1},
		{"status_after_issuance", "/v1/session/agent-status", true, false, 1},
		{"snapshot_after_issuance", "/v1/snapshot", true, false, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			bootstraps, failures, deletes := 0, 0, 0
			client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				path := request.URL.Path
				if path == "/v1/sessions/agent" {
					bootstraps++
				}
				if path == test.failingPath && failures == 0 {
					failures++
					return responseWith(503, `{"error":{"code":"server_stopping"}}`), nil
				}
				if path == "/v1/sessions/agent" {
					return responseWith(201, `{"room_instructions":`+roomPolicyFixtureJSON+`,"session_handle":"ses_new","member":{"id":"mem_test","authority_epoch":1}}`), nil
				}
				if request.Method == "DELETE" {
					deletes++
					return responseWith(204, ""), nil
				}
				if path == "/v1/snapshot" {
					return responseWith(200, `{"room_instructions":`+roomPolicyFixtureJSON+`}`), nil
				}
				return responseWith(200, `{}`), nil
			})}
			useConnect(t, func(context.Context, Options) (*http.Client, error) { return client, nil })
			options := testOptions()
			options.BootstrapStoppingRetry = test.enabled
			// Exercise establish (including status and snapshot), without
			// unrelated background streams racing the fixture counters.
			_ = options.normalize()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			room := &Room{options: options, ctx: ctx, cancel: cancel}
			err := room.establish(ctx, 0, false)
			if (err == nil) != test.succeeds || bootstraps != test.wantBootstraps {
				t.Fatalf("bootstraps=%d err=%v", bootstraps, err)
			}
			if test.failingPath != "/v1/sessions/agent" && deletes != 1 {
				t.Fatalf("issued session cleanup=%d, want 1", deletes)
			}
			if err == nil {
				_ = room.closeSession(client, "ses_new")
			}
		})
	}
}
