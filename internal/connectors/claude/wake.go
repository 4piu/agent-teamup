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
		_ = target.Wake(ctx, connectorchat.FormatMailboxSummary(wake.MailboxSummary))
	}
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
