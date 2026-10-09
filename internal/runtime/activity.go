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
	"github.com/4piu/agent-teamup/internal/settings"
)

// EnsureUse starts or reuses the server and records one use, so an explicit
// `teamup server ensure` leaves startup grace. A use refused because the
// server began draining is retried on a fresh server; that refusal proves it
// was never admitted.
func EnsureUse(ctx context.Context, start string) (Status, error) {
	for {
		status, err := Ensure(ctx, start)
		if err != nil {
			return Status{}, err
		}
		err = postActivity(ctx, status.SocketPath)
		if !errors.Is(err, errNotAdmittedDraining) {
			return status, err
		}
		select {
		case <-ctx.Done():
			return Status{}, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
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
		return fmt.Errorf("record activity: %w", err)
	}
	defer response.Body.Close()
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
