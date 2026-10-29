package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
)

// R-24 / D-R24: only the recorded native shapes can require human action.
func TestClassifyClaudeNativeEvidence(t *testing.T) {
	for _, row := range []struct {
		name, frames, stderr string
		want                 failureClass
	}{
		{"login", `[{"type":"assistant","error":"authentication_failed"},{"type":"result","is_error":true}]`, "", authRequired},
		{"expired", `[{"type":"assistant","error":"authentication_failed","message":{"content":"arbitrary text"}},{"type":"result","is_error":true}]`, "", authRequired},
		{"deleted", `[{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":0}]`, "No conversation found with session ID: abc", conversationUnavailable},
		{"auth text alone", `[{"type":"assistant","message":{"content":"Not logged in"}},{"type":"result","is_error":true}]`, "", recoverable},
		{"auth result first", `[{"type":"result","is_error":true},{"type":"assistant","error":"authentication_failed"}]`, "", recoverable},
		{"auth no result", `[{"type":"assistant","error":"authentication_failed"}]`, "", recoverable},
		{"auth success", `[{"type":"assistant","error":"authentication_failed"},{"type":"result","is_error":false}]`, "", recoverable},
		{"auth then successful turn", `[{"type":"assistant","error":"authentication_failed"},{"type":"result","is_error":true},{"type":"result","is_error":false}]`, "", recoverable},
		{"deleted no turn count", `[{"type":"result","subtype":"error_during_execution","is_error":true}]`, "No conversation found with session ID: abc", recoverable},
		{"deleted null turn count", `[{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":null}]`, "No conversation found with session ID: abc", recoverable},
		{"deleted nonzero turns", `[{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":1}]`, "No conversation found with session ID: abc", recoverable},
		{"deleted assistant", `[{"type":"assistant"},{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":0}]`, "No conversation found with session ID: abc", recoverable},
		{"deleted no stderr", `[{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":0}]`, "", recoverable},
		{"quota", `[{"type":"assistant","error":"rate_limit"},{"type":"result","is_error":true,"result":"quota exhausted"}]`, "", recoverable},
		{"setup", `[{"type":"result","is_error":true,"result":"setup required"}]`, "", recoverable},
	} {
		t.Run(row.name, func(t *testing.T) {
			var frames []json.RawMessage
			if err := json.Unmarshal([]byte(row.frames), &frames); err != nil {
				t.Fatal(err)
			}
			var observation claude.FailureObservation
			for _, frame := range frames {
				observation.Observe(frame)
			}
			err := observation.Failure(row.stderr)
			if err != nil {
				err = fmt.Errorf("native exited: %w", err)
			}
			if got := classifyClaude(err); got != row.want {
				t.Fatalf("class=%q want %q, error=%v", got, row.want, err)
			}
		})
	}
	for _, err := range []error{nil, errors.New("quota exhausted; sign in; no conversation")} {
		if got := classifyClaude(err); got != recoverable {
			t.Fatalf("unclassified %v became %s", err, got)
		}
	}
}
