package codex

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const codexSetupBudget = 20 * time.Second

func enrollCodex(ctx context.Context, subject, key, expectedRoomID string) (localroom.JoinResult, error) {
	return localroom.Enroll(ctx, localroom.Options{Profile: codexBYOCProfile(), Subject: subject,
		ExpectedRoomID: expectedRoomID, RequestTimeout: localRequestTimeout}, key)
}

func enrollmentHint(err error) error {
	switch {
	case errors.Is(err, localroom.ErrNotEnrolled):
		return fmt.Errorf("this Codex conversation has not joined Teamup; call join with a caller-chosen idempotency_key: %w", err)
	case errors.Is(err, localroom.ErrMemberDismissed):
		return fmt.Errorf("%s: %w", connectorchat.DismissedMembershipHint, err)
	case errors.Is(err, localroom.ErrManagedOwned):
		return fmt.Errorf("this conversation is currently managed; BYOC cannot attach it: %w", err)
	default:
		return err
	}
}

// Only the bootstrap POST's definite stopping refusal is retried. Snapshot or
// status failures after issuance, transport loss and room effects never enter
// this helper. All discovery/ensure/POST attempts share one setup budget.
func bootstrapWithStoppingRetry(parent context.Context, attempt func(context.Context) (*http.Client, bootstrapResponse, error)) (*http.Client, bootstrapResponse, error) {
	ctx, cancel := context.WithTimeout(parent, codexSetupBudget)
	defer cancel()
	for n := 0; ; n++ {
		if err := ctx.Err(); err != nil {
			return nil, bootstrapResponse{}, err
		}
		client, response, err := attempt(ctx)
		var failure *localAPIError
		if err == nil || n == 4 || !errors.As(err, &failure) || failure.status != http.StatusServiceUnavailable || failure.code != "server_stopping" || response.SessionHandle != "" {
			return client, response, err
		}
		if client != nil {
			client.CloseIdleConnections()
		}
		timer := time.NewTimer(time.Duration(1<<n) * 100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, bootstrapResponse{}, ctx.Err()
		case <-timer.C:
		}
	}
}
