package connectorchat

import (
	"context"
	"errors"
	"sync"

	"github.com/4piu/agent-teamup/internal/settings"
)

// OperationSettings records the immutable snapshot belonging to the session
// generation that served an operation. It is carried only in process; it does
// not add a public wire field.
type OperationSettings struct {
	mu       sync.RWMutex
	snapshot settings.Snapshot
	set      bool
}

type operationSettingsKey struct{}

func WithOperationSettings(ctx context.Context) (context.Context, *OperationSettings) {
	value := &OperationSettings{}
	return context.WithValue(ctx, operationSettingsKey{}, value), value
}

func BindOperationSettings(ctx context.Context, room any) (context.Context, func() (settings.Settings, error)) {
	if _, ok := room.(interface{ OperationSettingsBound() }); !ok {
		return ctx, nil
	}
	if value, _ := ctx.Value(operationSettingsKey{}).(*OperationSettings); value != nil {
		seedOperationSettings(ctx, room)
		return ctx, value.Settings
	}
	bound, value := WithOperationSettings(ctx)
	seedOperationSettings(bound, room)
	return bound, value.Settings
}

func seedOperationSettings(ctx context.Context, room any) {
	if source, ok := room.(interface {
		PresentationSettings(context.Context) (settings.Settings, error)
	}); ok {
		if current, err := source.PresentationSettings(ctx); err == nil {
			if snapshot, snapshotErr := settings.NewSnapshot(current); snapshotErr == nil {
				RecordOperationSettings(ctx, snapshot)
			}
		}
	}
}

func RecordOperationSettings(ctx context.Context, snapshot settings.Snapshot) {
	value, _ := ctx.Value(operationSettingsKey{}).(*OperationSettings)
	if value == nil {
		return
	}
	value.mu.Lock()
	value.snapshot = snapshot
	value.set = true
	value.mu.Unlock()
}

func (value *OperationSettings) Settings() (settings.Settings, error) {
	if value == nil {
		return settings.Settings{}, errors.New("Teamup operation did not identify its serving settings")
	}
	value.mu.RLock()
	snapshot, set := value.snapshot, value.set
	value.mu.RUnlock()
	if !set {
		return settings.Settings{}, errors.New("Teamup operation did not identify its serving settings")
	}
	return snapshot.Values.Settings(settings.Defaults().DormantProbeIntervalMS), nil
}
