package connectorchat

import (
	"fmt"
	"strings"
)

// FormatMailboxSummary renders the same content-free line for a native wake,
// a prompt hook and a foreground status result. The summary's sender and
// priority hints are already bounded by the server; an inbox read, not this
// line, supplies message content and the complete recipient identities.
//
// Decision: share this formatter across those boundaries. Serves: consistent
// unread, notice and priority hints without pushing message content. Evidence:
// the summary route and live wake carry the same MailboxSummary fields.
// Alternative: each adapter formats its own line, duplicating notice-only and
// priority handling. Cost: one pure helper, with no I/O or read-state changes.
func FormatMailboxSummary(summary MailboxSummary) string {
	if summary.UnreadTotal == 0 {
		return "Teamup: 0 unread."
	}
	var line strings.Builder
	if summary.UnreadNotices == summary.UnreadTotal {
		fmt.Fprintf(&line, "Teamup: %d unread %s", summary.UnreadNotices, plural(summary.UnreadNotices, "notice"))
	} else {
		fmt.Fprintf(&line, "Teamup: %d unread", summary.UnreadTotal)
		var details []string
		if summary.UnreadPriority > 0 {
			details = append(details, fmt.Sprintf("%d priority", summary.UnreadPriority))
		}
		if summary.UnreadNotices > 0 {
			details = append(details, fmt.Sprintf("%d %s", summary.UnreadNotices, plural(summary.UnreadNotices, "notice")))
		}
		if len(details) > 0 {
			fmt.Fprintf(&line, " (%s)", strings.Join(details, ", "))
		}
	}
	if len(summary.Senders) > 0 {
		labels := make([]string, 0, len(summary.Senders))
		for _, sender := range summary.Senders {
			labels = append(labels, strings.Join(strings.Fields(sender.Label), " "))
		}
		fmt.Fprintf(&line, "; from %s", strings.Join(labels, ", "))
	}
	if len(summary.PriorityIDs) > 0 {
		fmt.Fprintf(&line, "; priority IDs: %s", strings.Join(summary.PriorityIDs, ", "))
	}
	if summary.More {
		line.WriteString("; +more")
	}
	line.WriteString(". Read inbox.")
	return line.String()
}

func plural(count int64, singular string) string {
	if count == 1 {
		return singular
	}
	return singular + "s"
}
