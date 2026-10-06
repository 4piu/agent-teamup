package copilot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const bridgeSetupTimeout = 20 * time.Second

func copilotBYOCProfile() connectorchat.Profile {
	return connectorchat.Profile{AdapterID: AdapterID, AdapterVersion: AdapterVersion,
		SubjectNamespace: SubjectNamespace, DisplayPrefix: "Copilot", DisplayName: "Copilot worker", Description: "GitHub Copilot CLI BYOC conversation"}
}

func copilotEnrollmentHint(err error) error {
	switch {
	case errors.Is(err, localroom.ErrNotEnrolled):
		return fmt.Errorf("this Copilot conversation has not joined Teamup; call teamup_join with a caller-chosen idempotency_key (reinstall the extension if that tool is missing): %w", err)
	case errors.Is(err, localroom.ErrMemberDismissed):
		return fmt.Errorf("this member was dismissed; use a new explicit teamup_join intent or an operator restore of earlier opt-in: %w", err)
	case errors.Is(err, localroom.ErrManagedOwned):
		return fmt.Errorf("this conversation is service-managed; BYOC cannot take it over: %w", err)
	default:
		return err
	}
}

// Retry only a definite bootstrap refusal, never a handle-bearing response,
// uncertain request, join, status/snapshot phase or native effect.
func bootstrapCopilotWithStoppingRetry(parent context.Context, attempt func(context.Context) (*http.Client, bootstrapResponse, error)) (*http.Client, bootstrapResponse, error) {
	ctx, cancel := context.WithTimeout(parent, bridgeSetupTimeout)
	defer cancel()
	for n := 0; ; n++ {
		if err := ctx.Err(); err != nil {
			return nil, bootstrapResponse{}, err
		}
		client, value, err := attempt(ctx)
		var failure *roomAPIError
		if err == nil || n == 4 || !errors.As(err, &failure) || failure.status != http.StatusServiceUnavailable || failure.code != "server_stopping" || value.SessionHandle != "" {
			return client, value, err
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
