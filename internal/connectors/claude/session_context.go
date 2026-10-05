package claude

import (
	"encoding/json"
	"io"
)

const maxHookInputBytes = 1 << 20

// RunSessionContext is Teamup's Claude SessionStart command hook. It tells the
// agent its current Claude session ID, which every Teamup tool call carries
// (P6, temporary until Claude supplies conversation identity per call). It
// never blocks Claude: malformed input prints nothing and succeeds.
func RunSessionContext(input io.Reader, output io.Writer) error {
	data, err := io.ReadAll(io.LimitReader(input, maxHookInputBytes))
	if err != nil {
		return nil
	}
	var hook struct {
		SessionID     string `json:"session_id"`
		HookEventName string `json:"hook_event_name"`
	}
	if json.Unmarshal(data, &hook) != nil || hook.HookEventName != "SessionStart" {
		return nil
	}
	if canonical, err := canonicalSubject(hook.SessionID); err != nil || canonical != hook.SessionID {
		return nil
	}
	return json.NewEncoder(output).Encode(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":     "SessionStart",
			"additionalContext": "Teamup session_id: " + hook.SessionID + " — pass it as session_id on every Teamup tool call.",
		},
	})
}
