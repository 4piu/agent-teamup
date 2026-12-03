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
		SessionID      string  `json:"session_id"`
		HookEventName  string  `json:"hook_event_name"`
		Source         string  `json:"source"`
		AgentID        string  `json:"agent_id"`
		Error          string  `json:"error"`
		PromptID       string  `json:"prompt_id"`
		Prompt         *string `json:"prompt"`
		CWD            string  `json:"cwd"`
		Model          any     `json:"model"`
		TranscriptPath string  `json:"transcript_path"`
		SessionTitle   string  `json:"session_title"`
	}
	if json.Unmarshal(data, &hook) != nil {
		return nil
	}
	if canonical, err := canonicalSubject(hook.SessionID); err != nil || canonical != hook.SessionID {
		return nil
	}
	var transcriptTitle *transcriptTitle
	// Subagent events describe a subagent's turn, not the session's.
	if hook.AgentID == "" {
		if record, ok := hookEventRecord(hook.HookEventName, hook.Source, hook.Error, observed); ok {
			if record.Event == "stop" {
				record.PromptID = nativePromptID(hook.PromptID)
			}
			if record.Event == "user_prompt_submit" && hook.Prompt != nil {
				record.PersonStarted = !isDeliveryPrompt(*hook.Prompt)
			}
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
			title, err := recordTranscriptRuntime(hook.CWD, hook.SessionID, hook.TranscriptPath)
			if err != nil {
				fmt.Fprintf(diagnostics, "teamup: Claude transcript runtime not recorded: %v\n", err)
			}
			transcriptTitle = title
		}
	}
	// Subagent, compaction and title state. Subagent
	// start and stop carry the subagent's agent_id; other events from inside
	// a subagent describe that subagent and are skipped.
	if s3Events[hook.HookEventName] && (hook.AgentID == "" || hook.HookEventName == "SubagentStart" || hook.HookEventName == "SubagentStop") {
		event := s3Event{Event: hook.HookEventName, Source: hook.Source, AgentID: hook.AgentID, At: observed,
			SessionTitle: hook.SessionTitle, TranscriptTitle: transcriptTitle}
		if err := recordHookS3(hook.CWD, hook.SessionID, event); err != nil {
			fmt.Fprintf(diagnostics, "teamup: Claude subagent, compaction or title state not recorded: %v\n", err)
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

// s3Events are the hooks that change subagent, compaction or title state.
var s3Events = map[string]bool{
	"SubagentStart": true, "SubagentStop": true, "PreCompact": true, "PostCompact": true,
	"SessionStart": true, "Stop": true, "StopFailure": true, "UserPromptSubmit": true,
}

// recordHookS3 applies the event in the Teamup project that contains the
// hook's working directory. Outside a project it records nothing.
func recordHookS3(directory, sessionID string, event s3Event) error {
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
	return recordS3Event(selected.Root, sessionID, event)
}
