package localroom

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// CurrentRoomInstructions is a deep copy of authoritative context last observed
// on this Room. It does not assert presentation or a native memory write.
func (room *Room) CurrentRoomInstructions() *connectorchat.RoomInstructions {
	room.mu.RLock()
	defer room.mu.RUnlock()
	if room.closed || room.roomInstructions == nil {
		return nil
	}
	copy := room.roomInstructions.Clone()
	return &copy
}

// PendingRoomInstructions is a non-draining selection tagged with its session.
func (room *Room) PendingRoomInstructions() *connectorchat.PresentedRoomInstructions {
	room.mu.RLock()
	defer room.mu.RUnlock()
	if room.closed || room.pendingRoomInstructions == nil {
		return nil
	}
	return &connectorchat.PresentedRoomInstructions{Instructions: room.pendingRoomInstructions.Clone(), SessionGeneration: room.session.generation}
}

// ConsumePresentedRoomInstructions is post-success bookkeeping, never an
// acknowledgment. An old session/result cannot consume a newer pending body.
func (room *Room) ConsumePresentedRoomInstructions(shown *connectorchat.PresentedRoomInstructions) bool {
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.closed || shown == nil || room.pendingRoomInstructions == nil || room.session.generation != shown.SessionGeneration || !room.pendingRoomInstructions.Equal(shown.Instructions) {
		return false
	}
	room.pendingRoomInstructions = nil
	return true
}

func (room *Room) recordRoomInstructionsLocked(policy *connectorchat.RoomInstructions) error {
	if policy == nil {
		return errors.New("Teamup omitted current room policy")
	}
	if err := policy.Validate(); err != nil {
		return err
	}
	if room.options.ExpectedRoomID != "" && policy.RoomID != room.options.ExpectedRoomID {
		return errors.New("Teamup policy belongs to a different room")
	}
	if current := room.roomInstructions; current != nil {
		if current.RoomID != policy.RoomID {
			return errors.New("Teamup policy changed room identity")
		}
		if current.Revision > policy.Revision {
			return nil
		}
		if current.Revision == policy.Revision {
			if !current.Equal(*policy) {
				return errors.New("Teamup changed policy without changing its revision")
			}
			return nil
		}
	}
	copy := policy.Clone()
	room.roomInstructions = &copy
	if copy.Revision > 0 {
		pending := copy.Clone()
		room.pendingRoomInstructions = &pending
		room.signalRoomInstructionsLocked()
	}
	return nil
}

func (room *Room) bootstrapRoomInstructions(response connectorchat.BootstrapResponse, snapshot connectorchat.ContextSnapshot) (*connectorchat.RoomInstructions, error) {
	a, b := response.RoomInstructions, snapshot.RoomInstructions
	if a == nil || b == nil {
		return nil, errors.New("Teamup bootstrap or snapshot omitted room policy")
	}
	if err := a.Validate(); err != nil {
		return nil, err
	}
	if err := b.Validate(); err != nil {
		return nil, err
	}
	if a.RoomID != b.RoomID {
		return nil, errors.New("Teamup bootstrap and snapshot disagree on room identity")
	}
	if a.Revision == b.Revision && !a.Equal(*b) {
		return nil, errors.New("Teamup bootstrap and snapshot disagree on policy at the same revision")
	}
	if a.Revision > b.Revision {
		return a, nil
	}
	return b, nil
}

// ReadRoomInstructions is one bounded GET of the existing resource. It follows
// the caller's intent and existing request/reconnect rules, adds no Ensure or
// acknowledgment, and never consumes pending presentation state.
func (room *Room) ReadRoomInstructions(ctx context.Context) (*connectorchat.PresentedRoomInstructions, error) {
	ctx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	var policy connectorchat.RoomInstructions
	generation, err := room.doOnSession(ctx, http.MethodGet, "/v1/room/instructions", nil, nil, &policy)
	if err != nil {
		return nil, err
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.options.ExpectedRoomID != "" && policy.RoomID != room.options.ExpectedRoomID {
		return nil, errors.New("Teamup policy read belongs to a different room")
	}
	if room.roomInstructions != nil && policy.RoomID != room.roomInstructions.RoomID {
		return nil, errors.New("Teamup policy read changed room identity")
	}
	if room.closed {
		return nil, errClosed
	}
	if room.session.generation != generation {
		return nil, errors.New("Teamup policy read completed on a stale session generation")
	}
	if err := room.recordRoomInstructionsLocked(&policy); err != nil {
		return nil, fmt.Errorf("refresh room policy: %w", err)
	}
	return &connectorchat.PresentedRoomInstructions{Instructions: policy, SessionGeneration: generation}, nil
}

// signalRoomInstructionsLocked coalesces a local observation, never policy
// content or a delivery obligation. The caller holds room.mu.
func (room *Room) signalRoomInstructionsLocked() {
	if room.roomInstructionsReady == nil {
		room.roomInstructionsReady = make(chan struct{}, 1)
	}
	select {
	case room.roomInstructionsReady <- struct{}{}:
	default:
	}
}

// WaitRoomInstructionsChange waits for a local policy observation and returns
// the latest still-unpresented body with its current session generation. It
// performs no network work and does not consume pending presentation state.
// Multiple changes can coalesce; an already presented observation is skipped.
func (room *Room) WaitRoomInstructionsChange(ctx context.Context) (*connectorchat.PresentedRoomInstructions, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		room.mu.Lock()
		if room.closed {
			room.mu.Unlock()
			return nil, errClosed
		}
		if room.roomInstructionsReady == nil {
			room.roomInstructionsReady = make(chan struct{}, 1)
		}
		ready, fenced := room.roomInstructionsReady, room.fenced
		room.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-fenced:
			return nil, errClosed
		case <-ready:
			if pending := room.PendingRoomInstructions(); pending != nil {
				return pending, nil
			}
		}
	}
}

// IsCurrentRoomInstructions checks local eligibility for a best-effort hint:
// exact pending policy, current session, connected and not fenced. Native idle
// and Pause admission remain the adapter/manager's responsibility. It does not
// fetch, consume policy, claim persistence or establish a connection.
func (room *Room) IsCurrentRoomInstructions(shown *connectorchat.PresentedRoomInstructions) bool {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return shown != nil && !room.closed && room.connected && room.session.generation == shown.SessionGeneration && room.pendingRoomInstructions != nil && room.pendingRoomInstructions.Equal(shown.Instructions)
}
