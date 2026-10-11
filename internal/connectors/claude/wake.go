package claude

import (
	"context"
	"errors"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
)

// WakeTarget hands Claude one content-free wake-up line. The agent then reads
// its mailbox with its own tools; nothing here waits for a receipt, and a
// lost wake-up is repaired by the server's next reset or reminder.
type WakeTarget interface {
	Wake(context.Context, string) error
}

type wakeSource interface {
	NextMailboxWake(context.Context) (connectorchat.MailboxWake, error)
	IsCurrentSession(uint64) bool
}

// runWakes submits each wake-up of the room's current session until the room
// or ctx ends. A wake-up from a replaced session is dropped before it reaches
// Claude.
func runWakes(ctx context.Context, source wakeSource, target WakeTarget) {
	// Waking is background work: it never starts the server.
	ctx = connectorchat.Passive(ctx)
	for {
		wake, err := source.NextMailboxWake(ctx)
		if err != nil {
			return
		}
		if !source.IsCurrentSession(wake.Generation) {
			continue
		}
		// The session can retire during the summary read, so currency is
		// checked again right before the wake-up enters Claude.
		if text, current := currentMailboxLine(ctx, source, wake); current && ctx.Err() == nil && source.IsCurrentSession(wake.Generation) {
			_ = target.Wake(ctx, text)
		}
	}
}

// currentMailboxLine renders the mailbox as it is at submission and reports
// false when nothing is left unread. A room without a summary reader, or a
// failed read, keeps the hint's own summary.
//
// Decision: re-read the passive summary before each wake-up. Serves: a hint
// that waited behind earlier ones neither announces mail the agent already
// read nor a stale count. Evidence: agents saw "1 unread", "2 unread", ...
// lines after reading the inbox, and "a notification but no new mail".
// Alternative: trust the admission-time summary. Cost: one passive summary
// GET per wake-up; it does not mark the inbox read or acknowledge anything.
func currentMailboxLine(ctx context.Context, source any, wake connectorchat.MailboxWake) (string, bool) {
	summary := wake.MailboxSummary
	if reader, ok := source.(interface {
		MailboxSummary(context.Context) (connectorchat.MailboxSummary, error)
	}); ok {
		if fresh, err := reader.MailboxSummary(ctx); err == nil {
			summary = fresh
		}
	}
	if summary.UnreadTotal == 0 {
		return "", false
	}
	return connectorchat.FormatMailboxSummary(summary), true
}

// Wake queues the line in the managed Claude conversation. The driver protocol
// identifies every request by an input ID; each wake-up gets a fresh one.
func (client *DriverClient) Wake(ctx context.Context, text string) error {
	inputID, err := identity.Generate("inp")
	if err != nil {
		return err
	}
	_, err = client.Execute(ctx, inputID, text)
	return err
}

var errNoWakeSource = errors.New("Claude room cannot receive mailbox wake-ups")
