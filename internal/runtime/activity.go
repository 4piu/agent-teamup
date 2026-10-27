//go:build linux

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"time"

	"github.com/4piu/agent-teamup/internal/activity"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/settings"
)

// ErrUseStatusUnavailable means the use was admitted and recorded, but the
// status read afterwards failed. The returned status predates the use.
var ErrUseStatusUnavailable = errors.New("the use was recorded, but the server status could not be read afterwards")

// EnsureUse starts or reuses the server and records one use, so an explicit
// `teamup server ensure` leaves startup grace. Only a refusal proving the use
// was never admitted (not_admitted_draining) is retried, on a fresh server.
// Any other failure, including a lost response, is returned without replay.
// After a recorded use it reads the status again, passively.
func EnsureUse(ctx context.Context, start string) (Status, error) {
	return ensureUse(ctx,
		func() (Status, error) { return Ensure(ctx, start) },
		func(socketPath string) error { return postActivity(ctx, socketPath) },
		func() (Status, error) { return GetStatus(ctx, start) },
		func() <-chan time.Time { return time.After(20 * time.Millisecond) },
	)
}

func ensureUse(ctx context.Context, ensure func() (Status, error), post func(string) error,
	refresh func() (Status, error), backoff func() <-chan time.Time) (Status, error) {
	for {
		status, err := ensure()
		if err != nil {
			return Status{}, err
		}
		err = post(status.SocketPath)
		if errors.Is(err, errNotAdmittedDraining) {
			select {
			case <-ctx.Done():
				return Status{}, ctx.Err()
			case <-backoff():
			}
			continue
		}
		if err != nil {
			return Status{}, err
		}
		refreshed, err := refresh()
		if err != nil {
			return status, fmt.Errorf("%w: %v", ErrUseStatusUnavailable, err)
		}
		return refreshed, nil
	}
}

var errNotAdmittedDraining = errors.New("server is draining; the use was not admitted")

func postActivity(ctx context.Context, socketPath string) error {
	if err := validateSocket(socketPath); err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://teamup/v1/activity", nil)
	if err != nil {
		return err
	}
	request.Header.Set(activity.IntentHeader, activity.IntentUse)
	client := unixHTTPClient(socketPath)
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		// The request may or may not have been admitted: never replayed.
		return fmt.Errorf("record activity: %w", err)
	}
	defer response.Body.Close()
	return activityResult(response)
}

// activityResult classifies the activity response. Only a 503 with the exact
// not_admitted_draining code proves the use was never admitted.
func activityResult(response *http.Response) error {
	if response.StatusCode == http.StatusNoContent {
		return nil
	}
	var document struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&document)
	if response.StatusCode == http.StatusServiceUnavailable && document.Error.Code == "not_admitted_draining" {
		return errNotAdmittedDraining
	}
	return fmt.Errorf("record activity returned HTTP %d %s", response.StatusCode, document.Error.Code)
}

// ProjectSettings reads the project's effective settings.
func ProjectSettings(ctx context.Context, start string) (settings.Settings, error) {
	resolved, err := resolve(ctx, start)
	if err != nil {
		return settings.Settings{}, err
	}
	return *resolved.config.Settings, nil
}
