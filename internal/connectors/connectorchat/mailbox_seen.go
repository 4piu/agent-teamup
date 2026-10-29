package connectorchat

import (
	"context"
	"strings"
)

type MailboxSeenReporter interface {
	ReportWholeMessages(context.Context, []ReadAheadItem) error
}

// ReportMailboxSeen runs only after successful final output encoding. The
// per-item Complete metadata, not PresentedIDs or an aggregate page flag,
// proves which bodies reached the worker. The actor owns all Seen/record I/O.
func ReportMailboxSeen(ctx context.Context, room MailboxSeenReporter, result RenderedMailbox) {
	known := map[string]bool{}
	items := []ReadAheadItem{}
	for _, item := range result.Complete {
		if strings.HasPrefix(item.ID, "msg_") && !known[item.ID] {
			items = append(items, item)
			known[item.ID] = true
		}
	}
	for len(items) > 0 && ctx.Err() == nil {
		n := min(len(items), 100)
		if err := room.ReportWholeMessages(Passive(ctx), items[:n]); err != nil {
			return
		}
		items = items[n:]
	}
}
