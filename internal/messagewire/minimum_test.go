package messagewire

import (
	"math"
	"strings"
	"testing"
)

// The cross-rule extrapolates from two encodings; it must equal encoding the
// whole worst-case receipt directly.
func TestMinimumSendReceiptBytesMatchesDirectEncoding(t *testing.T) {
	id := strings.Repeat("0", 26)
	reply := "msg_" + id
	for _, count := range []int{0, 1, 2, 7, 10, 40} {
		message := Message{ID: reply, AcceptedSequence: math.MaxInt64,
			SenderMemberID: "mem_" + id, ChannelID: "chn_" + id,
			RecipientMemberIDs: []string{"mem_" + id}, Content: Content{Format: "text/markdown", Text: strings.Repeat("x", 1000)},
			Priority: "priority", ReplyToMessageID: &reply, CreatedAt: "9999-12-31T23:59:59.999999999Z",
			ReadState: []ReadState{{MemberID: "mem_" + id, State: "unread"}}, Attachments: []Attachment{},
		}
		for range count {
			message.Attachments = append(message.Attachments, worstAttachment)
		}
		direct, err := SendReceiptBytes(message, strings.Repeat("x", 128))
		if err != nil {
			t.Fatal(err)
		}
		derived, ok := MinimumSendReceiptBytes(1000, int64(count))
		if !ok || derived != direct {
			t.Fatalf("count %d: derived %d (ok %v), direct %d", count, derived, ok, direct)
		}
	}
	if _, ok := MinimumSendReceiptBytes(1<<20, math.MaxInt64); ok {
		t.Fatal("overflowing attachment count was accepted")
	}
}

// No permitted single character encodes longer than the one chosen for the
// worst-case name and media type.
func TestWorstAttachmentUsesCostliestCharacters(t *testing.T) {
	cost := func(value string) int64 {
		n, err := SendReceiptBytes(Message{Attachments: []Attachment{{FileName: value}}}, "")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	worstName := cost(worstAttachment.FileName)
	for r := rune(0x20); r <= 0x10ffff; r++ {
		if r == '/' || r == 0x7f || r >= 0x80 && r < 0xa0 || r >= 0xd800 && r <= 0xdfff {
			continue
		}
		value := strings.Repeat(string(r), MaxAttachmentFileNameBytes/len(string(r)))
		if got := cost(value); got > worstName {
			t.Fatalf("%U encodes %d bytes, more than the chosen worst %d", r, got, worstName)
		}
	}
}
