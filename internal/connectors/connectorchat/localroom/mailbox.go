package localroom

import (
	"context"
	"net/http"
	"net/url"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/settings"
)

// Mailbox reads unread entries without acknowledging them. Unlike history,
// its default is oldest-first and needs no snapshot watermark. It follows the
// caller's intent; foreground tools use their ordinary acquisition path.
func (room *Room) Mailbox(ctx context.Context, input connectorchat.MailboxRequest) (connectorchat.MailboxPage, error) {
	var page connectorchat.MailboxPage
	query, err := connectorchat.MailboxQuery(input)
	if err != nil {
		return page, err
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return page, err
	}
	err = room.readPage(ctx, room.mailboxPath()+"/inbox", values, &page)
	return page, err
}

// WakeMailbox makes exactly one non-observing inbox request and returns the
// immutable settings snapshot from the session generation that served it.
func (room *Room) WakeMailbox(ctx context.Context) (connectorchat.MailboxPage, settings.Settings, error) {
	var page connectorchat.MailboxPage
	ctx, served := connectorchat.WithOperationSettings(connectorchat.Passive(ctx))
	ctx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	if err := room.do(ctx, http.MethodGet, room.mailboxPath()+"/inbox?after_sequence=0&limit=100&observe=false", nil, nil, &page); err != nil {
		return page, settings.Settings{}, err
	}
	policy, err := served.Settings()
	return page, policy, err
}

// WakePresentationState copies already-observed names and pending-policy state.
// It performs no request and consumes no instruction presentation.
func (room *Room) WakePresentationState() (map[string]any, bool) {
	room.mu.RLock()
	pending := len(room.pendingInstructions) != 0 || room.pendingRoomInstructions != nil
	snapshot := map[string]any{"members": append([]connectorchat.Member(nil), room.contextSnapshot.Members...), "channels": append([]struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}(nil), room.contextSnapshot.Channels...)}
	room.mu.RUnlock()
	room.attachmentsMu.Lock()
	snapshot["attachments_dir"] = room.attachments
	room.attachmentsMu.Unlock()
	return snapshot, pending
}

func (room *Room) PrepareWakePrompt(ctx context.Context, wake connectorchat.MailboxWake) connectorchat.WakePrompt {
	return connectorchat.PrepareWakePrompt(ctx, room, wake)
}

// MailboxSummary is a background observation for hooks and status rendering.
// An explicitly invoked status tool still acquires its room as a foreground
// use before making this passive request.
func (room *Room) MailboxSummary(ctx context.Context) (connectorchat.MailboxSummary, error) {
	var summary connectorchat.MailboxSummary
	ctx, cancel := context.WithTimeout(connectorchat.Passive(ctx), room.options.RequestTimeout)
	defer cancel()
	err := room.do(ctx, http.MethodGet, room.mailboxPath()+"/inbox/summary", nil, nil, &summary)
	return summary, err
}

// AcknowledgeEntries settles only the supplied message and notice IDs. This
// POST is always a passive drain finalizer, even for an agent tool. The caller
// registers any foreground use separately, before invoking this method.
func (room *Room) AcknowledgeEntries(ctx context.Context, ids []string) (connectorchat.MailboxAcknowledgment, error) {
	var result connectorchat.MailboxAcknowledgment
	body, err := connectorchat.EncodeMailboxAcknowledgment(ids)
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(connectorchat.Passive(ctx), room.options.RequestTimeout)
	defer cancel()
	err = room.do(ctx, http.MethodPost, room.mailboxPath()+"/inbox:acknowledge", body, nil, &result)
	return result, err
}

// MarkSeen reports selected presentation, never a fetch. It is passive and
// time-bounded; it never Ensures, reconnects inline, or acknowledges entries.
func (room *Room) MarkSeen(ctx context.Context, ids []string) (connectorchat.MailboxSeen, error) {
	var result connectorchat.MailboxSeen
	body, err := connectorchat.EncodeMailboxSeen(ids)
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(connectorchat.Passive(ctx), room.options.RequestTimeout)
	defer cancel()
	err = room.do(ctx, http.MethodPost, room.mailboxPath()+"/inbox:seen", body, nil, &result)
	return result, err
}

// Message reads a whole message by ID, including its current per-recipient
// read state. Model-facing excerpts are a separate projection.
func (room *Room) Message(ctx context.Context, id string) (map[string]any, error) {
	if err := identity.Validate(id, "msg"); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	return room.getObject(ctx, "/v1/messages/"+url.PathEscape(id))
}

// Notice reads a whole private notice from this member's mailbox, including
// after acknowledgment or deletion of the message it describes.
func (room *Room) Notice(ctx context.Context, id string) (map[string]any, error) {
	if err := identity.Validate(id, "ntc"); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	return room.getObject(ctx, room.mailboxPath()+"/notices/"+url.PathEscape(id))
}

func (room *Room) mailboxPath() string {
	return "/v1/members/" + url.PathEscape(room.Attachment().MemberID)
}

// DeliveryFenceState reads this member's own durable delivery fence ("released" or "fenced"). The connector asks before
// a wake start, because a fenced member (Pause) must receive none. It is a self-only passive read.
func (room *Room) DeliveryFenceState(ctx context.Context) (string, error) {
	var result struct {
		Fence struct {
			State string `json:"state"`
		} `json:"fence"`
	}
	ctx, cancel := context.WithTimeout(connectorchat.Passive(ctx), room.options.RequestTimeout)
	defer cancel()
	if err := room.do(ctx, http.MethodGet, room.mailboxPath()+"/delivery-fence", nil, nil, &result); err != nil {
		return "", err
	}
	return result.Fence.State, nil
}
