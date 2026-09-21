package cli

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins"
)

func TestCleanClientCancellationRejectsCleanupFailure(t *testing.T) {
	if !cleanClientCancellation(context.Canceled) {
		t.Fatal("clean cancellation was not accepted")
	}
	err := errors.Join(context.Canceled, fmt.Errorf("%w: fixture", plugins.ErrClientStopFailed))
	if cleanClientCancellation(err) {
		t.Fatal("cleanup failure was hidden as clean cancellation")
	}
}
