package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/project"
)

const maxHookInputBytes = 1 << 20

// RunSessionContext is Teamup's Claude command hook. On SessionStart it tells
// the agent its current Claude session ID, which every Teamup tool call
// carries (P6, temporary until Claude supplies conversation identity per
// call). On every installed lifecycle event it also records the session's
// last turn-level observation for the connector. It never blocks
// Claude: malformed input prints nothing and succeeds, and a record that
// cannot be written is reported on diagnostics while the hook still succeeds.
func RunSessionContext(input io.Reader, output, diagnostics io.Writer) error {
	// The observation time is the hook's entry, before any lock wait.
	observed := time.Now().UTC()
	data, err := io.ReadAll(io.LimitReader(input, maxHookInputBytes))
	if err != nil {
		return nil
	}
	var hook struct {
		SessionID      string `json:"session_id"`
		HookEventName  string `json:"hook_event_name"`
		Source         string `json:"source"`
		AgentID        string `json:"agent_id"`
		Error          string `json:"error"`
		CWD            string `json:"cwd"`
		Model          any    `json:"model"`
		TranscriptPath string `json:"transcript_path"`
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
			if err := recordHookEvent(hook.CWD, hook.SessionID, record); err != nil {
				fmt.Fprintf(diagnostics, "teamup: Claude lifecycle record not written: %v\n", err)
			}
		}
		// SessionStart's model is optional; the status line supersedes it.
		if model, ok := hook.Model.(string); ok && hook.HookEventName == "SessionStart" && model != "" {
			patch := connectorchat.RuntimePatch{Model: &connectorchat.RuntimeModel{ID: model, ObservedAt: observed, Source: sessionStartSource}}
			if err := recordHookRuntime(hook.CWD, hook.SessionID, patch); err != nil {
				fmt.Fprintf(diagnostics, "teamup: Claude runtime record not written: %v\n", err)
			}
		}
		// A turn's end, or a resumed session, has its last runtime items in
		// the transcript, which every session writes even when Claude never
		// runs the status line.
		if hook.HookEventName == "Stop" || hook.HookEventName == "SessionStart" {
			if err := recordTranscriptRuntime(hook.CWD, hook.SessionID, hook.TranscriptPath); err != nil {
				fmt.Fprintf(diagnostics, "teamup: Claude transcript runtime not recorded: %v\n", err)
			}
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
// hook's working directory. Outside a project it records nothing, which is
// not an error.
func recordHookEvent(directory, sessionID string, record eventRecord) error {
	if directory == "" {
		var err error
		if directory, err = os.Getwd(); err != nil {
			return err
		}
	}
	selected, err := project.Discover(context.Background(), directory)
	if err != nil {
		return nil
	}
	return writeEventRecord(selected.Root, sessionID, record)
}

// recordHookRuntime writes runtime items in the Teamup project that contains
// the hook's working directory, waiting for the session's lock like the
// lifecycle record. Outside a project it records nothing.
func recordHookRuntime(directory, sessionID string, patch connectorchat.RuntimePatch) error {
	if err := patch.Validate(); err != nil {
		return err
	}
	if directory == "" {
		var err error
		if directory, err = os.Getwd(); err != nil {
			return err
		}
	}
	selected, err := project.Discover(context.Background(), directory)
	if err != nil {
		return nil
	}
	return writeRuntimeRecord(selected.Root, sessionID, patch, true)
}
