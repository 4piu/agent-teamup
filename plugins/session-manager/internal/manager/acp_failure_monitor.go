package manager

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// retained is evaluated under manager.mu so a stale fault observer cannot
// change the availability of a replacement controller generation.
func (manager *NativeManager) recordACPControlCleanupFailure(bindingID string, captured *store.ControlRelease, cleanupErr error, retained func() bool) {
	if cleanupErr == nil || retained == nil {
		return
	}
	cause := []rune(strings.TrimSpace(strings.ReplaceAll(strings.ToValidUTF8(cleanupErr.Error(), "\uFFFD"), "\x00", " ")))
	if len(cause) > 180 {
		cause = cause[:180]
	}
	summary := strings.TrimSpace("Owned ACP controller cleanup could not be verified; control remains unavailable: " + string(cause))
	acquisitionID := ""
	if captured != nil {
		acquisitionID = captured.Owner.AcquisitionID
	}
	for {
		manager.mu.Lock()
		if !retained() {
			manager.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), persistenceTimeout)
		binding, err := manager.store.Get(ctx, bindingID)
		if err == nil {
			_, err = manager.store.RecordControllerCleanupFailure(ctx, bindingID, binding.Revision, acquisitionID, summary)
		}
		cancel()
		manager.mu.Unlock()
		if !errors.Is(err, store.ErrRevision) && !errors.Is(err, store.ErrReserved) {
			return
		}
		timer := time.NewTimer(10 * time.Millisecond)
		<-timer.C
	}
}
