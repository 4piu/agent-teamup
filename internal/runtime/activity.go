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

// AgentsAfterServerRestart reads whether managed agents come back after the
// server stops and starts again.
func AgentsAfterServerRestart(ctx context.Context, start string) (plugins.AgentsAfterServerRestart, error) {
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return "", err
	}
	return readAgentsAfterServerRestart(filepath.Join(resolved.paths.ConfigDir, "config.json"))
}

// SetAgentsAfterServerRestart stores agents_after_server_restart. A running
// server classifies its next stop by it.
func SetAgentsAfterServerRestart(ctx context.Context, start, value string) (plugins.AgentsAfterServerRestart, error) {
	choice, err := plugins.ParseAgentsAfterServerRestart(value)
	if err != nil {
		return "", err
	}
	resolved, err := resolve(ctx, start)
	if err != nil {
		return "", err
	}
	lock, err := localruntime.AcquireLifecycleLock(ctx, resolved.paths.LifecycleLock)
	if err != nil {
		return "", err
	}
	defer lock.Release()
	path := filepath.Join(resolved.paths.ConfigDir, "config.json")
	config, err := readConfig(path)
	if err != nil {
		return "", err
	}
	config.AgentsAfterServerRestart = choice
	if err := writeConfig(path, config); err != nil {
		return "", err
	}
	return choice, nil
}

// SetIdleTimeout stores idle_timeout_ms. A running server adopts it when it
// next starts.
func SetIdleTimeout(ctx context.Context, start string, timeout time.Duration) (settings.Settings, error) {
	return setDurationSetting(ctx, start, "idle_timeout_ms", timeout, func(s *settings.Settings) *int64 { return &s.IdleTimeoutMS })
}

// SetDormantProbeInterval stores dormant_probe_interval_ms. A connector
// adopts it when it next becomes dormant.
func SetDormantProbeInterval(ctx context.Context, start string, interval time.Duration) (settings.Settings, error) {
	return setDurationSetting(ctx, start, "dormant_probe_interval_ms", interval, func(s *settings.Settings) *int64 { return &s.DormantProbeIntervalMS })
}

func setDurationSetting(ctx context.Context, start, name string, value time.Duration, field func(*settings.Settings) *int64) (settings.Settings, error) {
	if value%time.Millisecond != 0 {
		return settings.Settings{}, fmt.Errorf("%s must be a whole number of milliseconds", name)
	}
	resolved, err := resolve(ctx, start)
	if err != nil {
		return settings.Settings{}, err
	}
	lock, err := localruntime.AcquireLifecycleLock(ctx, resolved.paths.LifecycleLock)
	if err != nil {
		return settings.Settings{}, err
	}
	defer lock.Release()
	path := filepath.Join(resolved.paths.ConfigDir, "config.json")
	config, err := readConfig(path)
	if err != nil {
		return settings.Settings{}, err
	}
	selected := *config.Settings
	*field(&selected) = value.Milliseconds()
	if err := selected.Validate(); err != nil {
		return settings.Settings{}, err
	}
	config.Settings = &selected
	if config.explicitSettings != nil {
		config.explicitSettings[name] = true
	}
	if err := writeConfig(path, config); err != nil {
		return settings.Settings{}, err
	}
	return selected, nil
}
