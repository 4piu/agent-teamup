package copilot

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

var errCopilotRoomClosed = errors.New("Copilot room is closed")

// Fenced signals permanent attachment invalidation, not native pump completion.
func (room *copilotRoom) Fenced() <-chan struct{} {
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.fenced == nil {
		room.fenced = make(chan struct{})
		if room.closed {
			close(room.fenced)
		}
	}
	return room.fenced
}

func (room *copilotRoom) TerminalCause() error {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.terminal
}

func (room *copilotRoom) closedErr() error {
	room.mu.RLock()
	defer room.mu.RUnlock()
	if !room.closed {
		return nil
	}
	return errors.Join(room.terminal, errCopilotRoomClosed)
}

// The permanent decision and session snapshot are atomic. No I/O or wait runs
// under mu, so establish can fence while holding reconnectMu.
func (room *copilotRoom) markFenced(cause error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.closed {
		return
	}
	room.closed, room.connected, room.terminal = true, false, cause
	room.cleanupTarget = room.session
	room.cleanupDone = make(chan struct{})
	if room.fenced == nil {
		room.fenced = make(chan struct{})
	}
	close(room.fenced)
}

func (room *copilotRoom) closeSession(client *http.Client, handle string) error {
	if client == nil {
		return nil
	}
	defer client.CloseIdleConnections()
	if handle == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), roomRequestTimeout)
	defer cancel()
	return roomRequest(ctx, client, http.MethodDelete, "/v1/session", nil, handle, nil, nil)
}

// One claimant performs cleanup. A worker may call this: it never self-waits.
func (room *copilotRoom) finishFence() error {
	if room.cancel != nil {
		room.cancel()
	}
	room.mu.Lock()
	if room.cleanupDone == nil || room.cleanupClaimed {
		room.mu.Unlock()
		return nil
	}
	room.cleanupClaimed = true
	current, done := room.cleanupTarget, room.cleanupDone
	room.cleanupTarget = roomSession{}
	room.mu.Unlock()
	err := room.closeSession(current.client, current.handle)
	var failure *roomAPIError
	if localroom.AttachmentTerminalCause(err) != nil || (errors.As(err, &failure) && failure.status == http.StatusUnauthorized) {
		err = nil
	}
	if err != nil {
		err = fmt.Errorf("delete Teamup session: %w", err)
	}
	room.mu.Lock()
	room.cleanupResult = err
	room.mu.Unlock()
	close(done)
	return err
}

func (room *copilotRoom) waitClosed(ctx context.Context) error {
	room.drainOnce.Do(func() {
		room.drainDone = make(chan struct{})
		go func() { room.group.Wait(); close(room.drainDone) }()
	})
	room.mu.RLock()
	cleanup := room.cleanupDone
	room.mu.RUnlock()
	var waitErr error
	for _, done := range []<-chan struct{}{room.drainDone, cleanup} {
		if done == nil {
			continue
		}
		select {
		case <-done:
			continue
		default:
		}
		select {
		case <-done:
		case <-ctx.Done():
			waitErr = errors.Join(waitErr, fmt.Errorf("Teamup room cleanup or workers did not finish: %w", ctx.Err()))
		}
	}
	room.mu.RLock()
	err := room.cleanupResult
	room.mu.RUnlock()
	return errors.Join(err, waitErr)
}
