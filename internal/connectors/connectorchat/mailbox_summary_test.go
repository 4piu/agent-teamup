package connectorchat

import (
	"strings"
	"testing"
)

func TestFormatMailboxSummary(t *testing.T) {
	for _, test := range []struct {
		name    string
		summary MailboxSummary
		want    string
	}{
		{"empty", MailboxSummary{}, "Teamup: 0 unread."},
		{"normal", MailboxSummary{UnreadTotal: 2, Senders: []MailboxSender{{MemberID: "mem_a", Label: "Alice"}}}, "Teamup: 2 unread; from Alice. Read inbox."},
		{"one_notice", MailboxSummary{UnreadTotal: 1, UnreadNotices: 1}, "Teamup: 1 unread notice. Read inbox."},
		{"notices_only", MailboxSummary{UnreadTotal: 4, UnreadNotices: 4}, "Teamup: 4 unread notices. Read inbox."},
		{"priority", MailboxSummary{UnreadTotal: 3, UnreadPriority: 1, PriorityIDs: []string{"msg_priority"}}, "Teamup: 3 unread (1 priority); priority IDs: msg_priority. Read inbox."},
		{"mixed", MailboxSummary{UnreadTotal: 6, UnreadPriority: 2, UnreadNotices: 1, Senders: []MailboxSender{{Label: "Alice"}, {Label: "Bob"}, {Label: "Cyd"}}, PriorityIDs: []string{"msg_p1", "msg_p2"}, More: true}, "Teamup: 6 unread (2 priority, 1 notice); from Alice, Bob, Cyd; priority IDs: msg_p1, msg_p2; +more. Read inbox."},
		{"multiline_label", MailboxSummary{UnreadTotal: 1, Senders: []MailboxSender{{Label: "  Alice\nSmith\r\n\t "}}}, "Teamup: 1 unread; from Alice Smith. Read inbox."},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := FormatMailboxSummary(test.summary); got != test.want {
				t.Fatalf("summary = %q, want %q", got, test.want)
			}
		})
	}
}

func TestFormatMailboxWakeAndHookUseTheSameContentFreeLine(t *testing.T) {
	summary := MailboxSummary{UnreadTotal: 2, UnreadPriority: 1, UnreadNotices: 1,
		Senders: []MailboxSender{{MemberID: "mem_sender", Label: "Alice"}}, PriorityIDs: []string{"msg_priority"}}
	wake := MailboxWake{Type: "mailbox.wake", MemberID: "mem_recipient", SessionID: "ses_internal", Kind: "priority", Reason: "reset", MailboxSummary: summary, Generation: 7}
	line := FormatMailboxSummary(wake.MailboxSummary)
	if line != FormatMailboxSummary(summary) {
		t.Fatal("hook and wake text differ")
	}
	for _, internal := range []string{wake.SessionID, wake.MemberID, wake.Type, wake.Reason, "acknowledge", "accepted", "delivered"} {
		if strings.Contains(line, internal) {
			t.Fatalf("summary contains %q: %s", internal, line)
		}
	}
}
