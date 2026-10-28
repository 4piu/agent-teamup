package messagewire

import (
	"encoding/json"
	"reflect"
	"testing"
)

// The decoder's null/omitted distinction follows it into the neutral package.
// Connector request tests still cover the enclosing send/tool call paths.
func TestAcknowledgmentIDsPreserveOmittedAndRejectNull(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want []string
		bad  bool
	}{
		{`{}`, nil, false}, {`{"acknowledge_ids":[]}`, []string{}, false},
		{`{"acknowledge_ids":["msg_one","ntc_two"]}`, []string{"msg_one", "ntc_two"}, false},
		{`{"acknowledge_ids":null}`, nil, true}, {`{"acknowledge_ids":true}`, nil, true},
		{`{"acknowledge_ids":[1]}`, nil, true},
	} {
		var got struct {
			IDs AcknowledgmentIDs `json:"acknowledge_ids"`
		}
		err := json.Unmarshal([]byte(tc.raw), &got)
		if (err != nil) != tc.bad {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		if !tc.bad && !reflect.DeepEqual([]string(got.IDs), tc.want) {
			t.Fatalf("%s: %#v want %#v", tc.raw, got.IDs, tc.want)
		}
	}
}
