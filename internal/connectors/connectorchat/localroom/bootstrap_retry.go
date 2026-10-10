package localroom

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

const bootstrapSetupBudget = 20 * time.Second

// Only the bootstrap POST's definite stopping refusal is retried. Snapshot or
// status failures after issuance, transport loss and room effects never enter
// this helper. All discovery/ensure/POST attempts share one setup budget.
func bootstrapWithStoppingRetry(parent context.Context, attempt func(context.Context) (*http.Client, connectorchat.BootstrapResponse, error)) (*http.Client, connectorchat.BootstrapResponse, error) {
	ctx, cancel := context.WithTimeout(parent, bootstrapSetupBudget)
	defer cancel()
	for n := 0; ; n++ {
		if err := ctx.Err(); err != nil {
			return nil, connectorchat.BootstrapResponse{}, err
		}
		client, response, err := attempt(ctx)
		var failure *apiError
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
			return nil, connectorchat.BootstrapResponse{}, ctx.Err()
		case <-timer.C:
		}
	}
}
