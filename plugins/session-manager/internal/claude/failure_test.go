package claude

import (
	"encoding/json"
	"errors"
	"testing"
)

// H10: the reused controller preserves native failure evidence, including a
// deleted-conversation result with no terminal_reason, before protocol exit.
func TestControllerRecordsNativeFailureEvidence(t *testing.T) {
	for _, row := range []struct {
		name              string
		frames            []string
		stderr            string
		auth, unavailable bool
	}{
		{"auth", []string{
			`{"type":"assistant","session_id":"` + scriptedSession + `","error":"authentication_failed"}`,
			`{"type":"result","session_id":"` + scriptedSession + `","subtype":"success","terminal_reason":"api_error","is_error":true}`,
		}, "", true, false},
		{"deleted", []string{
			`{"type":"result","session_id":"` + scriptedSession + `","subtype":"error_during_execution","num_turns":0,"is_error":true}`,
		}, "No conversation found with session ID: " + scriptedSession, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := &Controller{sessionID: scriptedSession, notify: make(chan struct{}), stderr: &boundedBuffer{limit: maximumStderr}}
			_, _ = c.stderr.Write([]byte(row.stderr))
			for _, frame := range row.frames {
				var event streamEnvelope
				if err := json.Unmarshal([]byte(frame), &event); err != nil {
					t.Fatal(err)
				}
				// The deleted-resume shape is also a protocol terminal; its native
				// evidence must survive that existing fail-closed validation.
				err := c.accept(event)
				if err != nil && row.name != "deleted" {
					t.Fatal(err)
				}
			}
			var failure *NativeFailure
			if !errors.As(c.NativeFailure(), &failure) || failure.AuthenticationFailed() != row.auth || failure.ConversationUnavailable() != row.unavailable {
				t.Fatalf("failure=%+v", c.NativeFailure())
			}
		})
	}
}

func TestFailureEvidenceIgnoresChildAndWrongSessionFrames(t *testing.T) {
	c := &Controller{sessionID: scriptedSession, notify: make(chan struct{})}
	for _, frame := range []string{
		`{"type":"assistant","session_id":"11111111-1111-4111-8111-111111111111","error":"authentication_failed"}`,
		`{"type":"assistant","session_id":"` + scriptedSession + `","parent_tool_use_id":"child","error":"authentication_failed"}`,
		`{"type":"result","session_id":"` + scriptedSession + `","subtype":"success","terminal_reason":"api_error","is_error":true}`,
	} {
		var event streamEnvelope
		if err := json.Unmarshal([]byte(frame), &event); err != nil {
			t.Fatal(err)
		}
		_ = c.accept(event)
	}
	var failure *NativeFailure
	if !errors.As(c.NativeFailure(), &failure) || failure.AuthenticationFailed() || failure.ConversationUnavailable() {
		t.Fatalf("unmatched failure classified: %+v", c.NativeFailure())
	}
}

// Stderr and stdout use independent pipes: an error result can be read before
// the diagnostic on stderr. The error carried to the actor must retain that
// evidence when Stop drains both pipes before classification.
func TestNativeFailureRetainsStderrArrivingAfterResult(t *testing.T) {
	c := &Controller{sessionID: scriptedSession, notify: make(chan struct{}), stderr: &boundedBuffer{limit: maximumStderr}, managed: true}
	var event streamEnvelope
	if err := json.Unmarshal([]byte(`{"type":"result","session_id":"`+scriptedSession+`","subtype":"error_during_execution","num_turns":0,"is_error":true}`), &event); err != nil {
		t.Fatal(err)
	}
	if err := c.accept(event); err != nil {
		t.Fatal(err)
	}
	var failure *NativeFailure
	if !errors.As(c.NativeFailure(), &failure) || failure.ConversationUnavailable() {
		t.Fatal(failure)
	}
	_, _ = c.stderr.Write([]byte("No conversation found with session ID: " + scriptedSession))
	if !failure.ConversationUnavailable() {
		t.Fatal("lost stderr evidence across process closure")
	}
}
