package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// maxStatusRequestBytes is the published per-request body limit of
// PUT /v1/session/agent-status (x-teamup-max-request-bytes).
const maxStatusRequestBytes = 64 << 10

// ErrRuntimeBudget refuses a runtime patch whose merged cache would not fit
// the status request beside the largest legal activity. The cache is
// unchanged.
var ErrRuntimeBudget = errors.New("runtime items do not fit the agent status request")

// runtimeBudget is what the runtime cache may take of the status request:
// the request limit minus the largest activity publication this room can
// send, so activity always keeps publishing.
//
// Decision: reserve the derived maximum activity envelope. Serves: an
// activity update never fails because runtime filled the request. Evidence:
// a nearly full cache plus a later maximal reason would exceed the limit.
// Alternative: refuse the later activity. Cost: unused space in most bodies.
var runtimeBudget = maxStatusRequestBytes - maxActivityBytes()

func maxActivityBytes() int {
	retry := time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.FixedZone("", -(23*3600+59*60)))
	// Control characters are the worst case for JSON escaping (\u0001).
	reason := &connectorchat.Reason{Code: strings.Repeat("x", 64), Summary: strings.Repeat("\x01", 1024), RetryAt: &retry}
	body, _ := json.Marshal(map[string]any{
		"status": "unavailable", "reason": reason, "observed_at": &retry,
		"native_support": connectorchat.NativeSupport{Start: true, Queue: true, Steer: true, Interrupt: true},
		"runtime":        json.RawMessage("{}"),
		"limit_hold":     map[string]time.Time{"since": retry, "resets_at": retry, "retry_at": retry},
	})
	return len(body)
}

// CheckRuntimeBudget checks whether runtime items fit beside the largest
// activity publication. Producers can use the same bound for temporary
// batches; UpdateRuntime also checks the complete merged cache.
func CheckRuntimeBudget(patch connectorchat.RuntimePatch) error {
	encoded, err := json.Marshal(patch)
	if err != nil || len(encoded) > runtimeBudget {
		return errors.Join(ErrRuntimeBudget, err)
	}
	return nil
}

// UpdateRuntime validates a producer's patch, merges each item into the
// room's cache (strictly later observations replace cached ones) and, when
// anything changed, publishes activity and the whole cache. A validation
// error or ErrRuntimeBudget leaves the cache unchanged. Once accepted, items
// stay cached if the publication fails in transport, so heartbeats retry
// them; a definite server rejection (such as an observation too far in the
// future) restores the previous cache. The whole update holds the
// publication lock, so a later patch never merges onto a candidate that is
// still in flight and may be rejected.
func (room *Room) UpdateRuntime(ctx context.Context, patch connectorchat.RuntimePatch) error {
	if err := patch.Validate(); err != nil {
		return err
	}
	patch = patch.Clone()
	room.statusMu.Lock()
	defer room.statusMu.Unlock()
	room.mu.Lock()
	merged, changed := room.runtime.Merge(patch)
	if !changed {
		room.mu.Unlock()
		return nil
	}
	if err := CheckRuntimeBudget(merged); err != nil {
		room.mu.Unlock()
		return err
	}
	previous := room.runtime
	room.runtime = merged
	room.mu.Unlock()
	err := room.sendStatus(connectorchat.Passive(ctx))
	if definiteRejection(err) {
		room.mu.Lock()
		room.runtime = previous
		room.mu.Unlock()
	}
	return err
}

// definiteRejection reports a server refusal of the request itself, which a
// retry of the same body cannot change.
func definiteRejection(err error) bool {
	var failure *apiError
	return errors.As(err, &failure) && (failure.status == http.StatusBadRequest || failure.status == http.StatusRequestEntityTooLarge)
}
