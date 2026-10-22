package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/project"
)

// NextMailboxWake waits for the next live wake hint, taking priority before
// normal when both are pending. One adapter-owned push worker consumes it,
// after its normal delayed admission. Receiving a hint does not fetch content,
// acknowledge entries, advance a cursor, or start the server.
//
// A returned hint can retire before native submission: the adapter must check
// IsCurrentSession(wake.Generation) at its native boundary. Call this from a
// StartWorker callback so Close cancels and joins the consumer.
func (room *Room) NextMailboxWake(ctx context.Context) (connectorchat.MailboxWake, error) {
	for {
		if err := ctx.Err(); err != nil {
			return connectorchat.MailboxWake{}, err
		}
		room.mu.Lock()
		if room.closed {
			room.mu.Unlock()
			return connectorchat.MailboxWake{}, room.closedErr()
		}
		var lifetimeDone <-chan struct{}
		if room.ctx != nil {
			if err := room.ctx.Err(); err != nil {
				room.mu.Unlock()
				return connectorchat.MailboxWake{}, err
			}
			lifetimeDone = room.ctx.Done()
		}
		var pending *connectorchat.MailboxWake
		if room.priorityWake != nil {
			pending, room.priorityWake = room.priorityWake, nil
		} else if room.normalWake != nil {
			pending, room.normalWake = room.normalWake, nil
		}
		if pending != nil {
			pending.ProjectRoot = room.projectRoot()
			room.mu.Unlock()
			return *pending, nil
		}
		ready := room.mailboxReadyLocked()
		fenced := room.fenced
		room.mu.Unlock()
		select {
		case <-ctx.Done():
			return connectorchat.MailboxWake{}, ctx.Err()
		case <-lifetimeDone:
			return connectorchat.MailboxWake{}, room.ctx.Err()
		case <-fenced:
			return connectorchat.MailboxWake{}, room.closedErr()
		case <-ready:
		}
	}
}

// projectRoot resolves the same project binding used by this room even when
// an adapter was started from a nested directory and left Options.ProjectRoot
// empty. Wake traces must follow the actual project rather than the process's
// current directory.
func (room *Room) projectRoot() string {
	start := room.options.ProjectRoot
	if start == "" {
		var err error
		start, err = os.Getwd()
		if err != nil {
			return ""
		}
	}
	discovered, err := project.Discover(room.ctx, start)
	if err != nil {
		return ""
	}
	return discovered.Root
}

func (room *Room) mailboxReadyLocked() chan struct{} {
	if room.mailboxReady == nil {
		room.mailboxReady = make(chan struct{}, 1)
	}
	return room.mailboxReady
}

func (room *Room) observeMailboxWake(source session, data string) error {
	var wake connectorchat.MailboxWake
	if err := json.Unmarshal([]byte(data), &wake); err != nil {
		return fmt.Errorf("decode Teamup mailbox wake: %w", err)
	}
	if wake.Type != "mailbox.wake" || identity.Validate(wake.WakeID, "wke") != nil || wake.MemberID == "" || wake.SessionID == "" ||
		(wake.Kind != "normal" && wake.Kind != "priority") {
		return errors.New("Teamup event stream returned an invalid mailbox wake")
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.closed || room.session.generation != source.generation {
		return nil
	}
	if room.session.id == "" {
		return errors.New("Teamup bootstrap omitted the session ID required for mailbox wakes")
	}
	if wake.MemberID != room.attachment.MemberID || wake.SessionID != room.session.id || source.id != room.session.id {
		return nil
	}
	wake.Generation = source.generation
	if wake.Kind == "priority" {
		room.priorityWake = &wake
	} else {
		room.normalWake = &wake
	}
	select {
	case room.mailboxReadyLocked() <- struct{}{}:
	default:
	}
	return nil
}
