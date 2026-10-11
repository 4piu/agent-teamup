package claude

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
)

const maxHookInputBytes = 1 << 20

// RunSessionContext is Teamup's Claude command hook. On SessionStart it tells
// the agent its current Claude session ID, which every Teamup tool call
// carries (P6, temporary until Claude supplies conversation identity per
// call). On every installed lifecycle event it also records the session's
// last turn-level observation for the connector (S1b B1). It never blocks
// Claude: malformed input or a failed record prints nothing and succeeds.
func RunSessionContext(input io.Reader, output io.Writer) error {
	// The observation time is the hook's entry, before any lock wait.
	observed := time.Now().UTC()
	data, err := io.ReadAll(io.LimitReader(input, maxHookInputBytes))
	if err != nil {
		return nil
	}
	var hook struct {
		SessionID     string `json:"session_id"`
		HookEventName string `json:"hook_event_name"`
		Source        string `json:"source"`
		AgentID       string `json:"agent_id"`
		Error         string `json:"error"`
		CWD           string `json:"cwd"`
	}
	if json.Unmarshal(data, &hook) != nil {
		return nil
	}
	if canonical, err := canonicalSubject(hook.SessionID); err != nil || canonical != hook.SessionID {
		return nil
	}
	// Subagent events describe a subagent's turn, not the session's.
	if hook.AgentID == "" {
		if record, ok := hookEventRecord(hook.HookEventName, hook.Source, hook.Error, observed); ok {
			recordHookEvent(hook.CWD, hook.SessionID, record)
		}
	}
	if hook.HookEventName != "SessionStart" {
		return nil
	}
	return json.NewEncoder(output).Encode(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":     "SessionStart",
			"additionalContext": "Teamup session_id: " + hook.SessionID + " — pass it as session_id on every Teamup tool call.",
		},
	})
}

// recordHookEvent writes the record in the Teamup project that contains the
// hook's working directory. Outside a project, or on any failure, it records
// nothing: the record is best-effort display evidence.
func recordHookEvent(directory, sessionID string, record eventRecord) {
	if directory == "" {
		var err error
		if directory, err = os.Getwd(); err != nil {
			return
		}
	}
	selected, err := project.Discover(context.Background(), directory)
	if err != nil {
		return
	}
	_ = writeEventRecord(selected.Root, sessionID, record)
}
