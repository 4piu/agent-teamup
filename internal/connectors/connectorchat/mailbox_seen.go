package connectorchat

import (
	"context"
	"strings"
)

type MailboxSeenReporter interface {
	MarkSeen(context.Context, []string) (MailboxSeen, error)
}

// ReportMailboxSeen is called only after final successful result preparation
// (after output encoding for one-call tools). Candidate sizing, background
// fetches and failed results must never call it. The selected IDs may refer to
// excerpts; this is not proof of full-body delivery or model consumption.
//
// Decision: make a bounded passive best-effort report, never a read failure or
// retry worker. Serves: timely presentation status without changing mail
// handling. Evidence: the renderer withholds fetched entries to fit its budget.
// Alternative: mark GETs, falsely counting withheld and badge-only fetches.
// Cost: one request per at most 100 presented message IDs; no native receipt.
func ReportMailboxSeen(ctx context.Context, room MailboxSeenReporter, result RenderedMailbox) {
	ids := make([]string, 0, len(result.PresentedIDs))
	known := make(map[string]bool)
	for _, id := range result.PresentedIDs {
		if strings.HasPrefix(id, "msg_") && !known[id] {
			known[id] = true
			ids = append(ids, id)
		}
	}
	for len(ids) > 0 && ctx.Err() == nil {
		count := min(len(ids), 100)
		if _, err := room.MarkSeen(Passive(ctx), ids[:count]); err != nil {
			return
		}
		ids = ids[count:]
	}
}
