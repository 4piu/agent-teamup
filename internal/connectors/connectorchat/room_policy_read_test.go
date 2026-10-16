package connectorchat

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type roomPolicyReadFixture struct {
	MailboxInstructionsRoom
	calls int
	value *PresentedRoomInstructions
	err   error
}

func (r *roomPolicyReadFixture) ReadRoomInstructions(context.Context) (*PresentedRoomInstructions, error) {
	r.calls++
	return r.value, r.err
}
func TestRoomPolicyReadSelectorValidationAndUnavailable(t *testing.T) {
	for _, raw := range []string{`{"room":true,"channel_id":""}`, `{"room":true,"revision":null}`, `{"room":true,"after_channel_id":""}`, `{"room":"yes"}`} {
		r := &roomPolicyReadFixture{}
		if _, err := ExecuteMailboxInstructionsTool(context.Background(), r, []byte(raw), MailboxPresentation{}); err == nil || r.calls != 0 {
			t.Fatalf("invalid read invoked reader: %s", raw)
		}
	}
	p := MailboxPresentation{SelfMemberID: snapshotTestID("mem", 1), MaxBytes: 8192, EncodedSize: MailboxMCPTextSizer(nil, mcp.Implementation{Name: "test", Version: "1"})}
	// Embedded nil snapshot cannot be used as a channel fallback.
	noReader := struct{ MailboxInstructionsRoom }{}
	if _, err := ExecuteMailboxInstructionsTool(context.Background(), noReader, []byte(`{"room":true}`), p); err == nil || !strings.Contains(err.Error(), "does not provide") {
		t.Fatal(err)
	}
	for _, readErr := range []error{errors.New("unavailable"), nil} {
		r := &roomPolicyReadFixture{value: &PresentedRoomInstructions{Instructions: sharedPolicy(2, strings.Repeat("<>&", 20000)), SessionGeneration: 5}, err: readErr}
		result, err := ExecuteMailboxInstructionsTool(context.Background(), r, []byte(`{"room":true}`), p)
		if readErr != nil {
			if err == nil {
				t.Fatal("read failure hidden")
			}
			continue
		}
		if err != nil || !result.Oversized || !result.RoomPolicyRead || result.PresentedRoomInstructions.SessionGeneration != 5 {
			t.Fatalf("whole room read: %+v %v", result, err)
		}
	}
}
