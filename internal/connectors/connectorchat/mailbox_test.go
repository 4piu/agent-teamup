package connectorchat

import (
	"encoding/json"
	"reflect"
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

func TestMailboxAcknowledgmentNamesEntriesNotACursor(t *testing.T) {
	message := "msg_00000000000000000000000000"
	notice := "ntc_00000000000000000000000000"
	ids := []string{notice, message, notice}
	body, err := EncodeMailboxAcknowledgment(ids)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string][]string
	if err := json.Unmarshal(body, &got); err != nil || len(got) != 1 || !reflect.DeepEqual(got["ids"], ids) {
		t.Fatalf("acknowledgment = %s, %v", body, err)
	}
	for _, invalid := range [][]string{nil, {}, {"mem_00000000000000000000000000"}, {"msg_not_an_id"}, make([]string, 101)} {
		if _, err := EncodeMailboxAcknowledgment(invalid); err == nil {
			t.Fatalf("invalid IDs accepted: %v", invalid)
		}
	}
}
