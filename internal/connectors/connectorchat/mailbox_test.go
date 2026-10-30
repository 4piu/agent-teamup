package connectorchat

import (
	"testing"
)

func TestMailboxQueryIsForwardOnlyAndNeedsNoWatermark(t *testing.T) {
	for _, test := range []struct {
		input MailboxRequest
		want  string
	}{
		{MailboxRequest{}, "after_sequence=0"},
		{MailboxRequest{AfterSequence: 7, Limit: 10, ChannelID: "chn_a&b"}, "after_sequence=7&channel_id=chn_a%26b&limit=10"},
	} {
		got, err := MailboxQuery(test.input)
		if err != nil || got != test.want {
			t.Fatalf("query = %q, %v; want %q", got, err, test.want)
		}
	}
	for _, input := range []MailboxRequest{{AfterSequence: -1}, {Limit: -1}, {Limit: 101}} {
		if _, err := MailboxQuery(input); err == nil {
			t.Fatalf("invalid request accepted: %+v", input)
		}
	}
}
