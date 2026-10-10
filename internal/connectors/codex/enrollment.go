package codex

import (
	"context"
	"errors"
	"fmt"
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
