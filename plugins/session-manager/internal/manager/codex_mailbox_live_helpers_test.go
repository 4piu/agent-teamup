//go:build linux

package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

type liveCodexMailboxDocument struct {
	Marker     string   `json:"-"`
	ID         string   `json:"id"`
	ChannelID  string   `json:"channel_id"`
	Recipients []string `json:"recipient_member_ids"`
	Priority   string   `json:"priority"`
	Content    struct {
		Text string `json:"text"`
	} `json:"content"`
	ReadState []struct {
		MemberID       string `json:"member_id"`
		State          string `json:"state"`
		AcknowledgedAt string `json:"acknowledged_at"`
	} `json:"read_state"`
}

func sendLiveCodexMailboxMessage(t *testing.T, workspace, teamupBinary, channelID, memberID, text, priority, key string) liveCodexMailboxDocument {
	t.Helper()
	output, err := runLiveCommand(workspace, teamupBinary, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", text, "--priority", priority, "--idempotency-key", key, "--json")
	if err != nil {
		t.Fatalf("admit %s Codex mailbox message: %v (%s)", priority, err, output)
	}
	message, err := decodeLiveCodexMailboxAdmission(output, channelID, memberID, text, priority)
	if err != nil {
		t.Fatalf("Codex mailbox admission: %v (%s)", err, output)
	}
	message.Marker = key
	return message
}

func decodeLiveCodexMailboxAdmission(output, channelID, memberID, text, priority string) (liveCodexMailboxDocument, error) {
	var admission struct {
		Message          liveCodexMailboxDocument `json:"message"`
		RecipientResults json.RawMessage          `json:"recipient_results"`
	}
	if err := json.Unmarshal([]byte(output), &admission); err != nil {
		return admission.Message, err
	}
	message := admission.Message
	if len(admission.RecipientResults) != 0 || !strings.HasPrefix(message.ID, "msg_") || message.ChannelID != channelID ||
		len(message.Recipients) != 1 || message.Recipients[0] != memberID || message.Content.Text != text || message.Priority != priority {
		return message, fmt.Errorf("admission changed message identity/content or returned retired delivery results")
	}
	state, err := liveCodexMailboxState(message, message.ID, memberID)
	if err != nil || state != "unread" {
		return message, fmt.Errorf("admission is not unread: state=%q err=%v", state, err)
	}
	return message, nil
}

func liveCodexMailboxState(message liveCodexMailboxDocument, messageID, memberID string) (string, error) {
	if message.ID != messageID || len(message.ReadState) != 1 || message.ReadState[0].MemberID != memberID {
		return "", fmt.Errorf("read state does not identify the exact message and recipient")
	}
	state := message.ReadState[0]
	switch state.State {
	case "unread", "closed":
		return state.State, nil
	case "acknowledged":
		if _, err := time.Parse(time.RFC3339Nano, state.AcknowledgedAt); err != nil {
			return "", fmt.Errorf("acknowledgment has no valid server timestamp: %w", err)
		}
		return state.State, nil
	default:
		return "", fmt.Errorf("unexpected mailbox state %q", state.State)
	}
}

func waitLiveCodexMailboxAcknowledged(t *testing.T, ctx context.Context, workspace, teamupBinary, messageID, memberID string) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	waitForLiveEvidence(t, waitCtx, "Codex acknowledgment of "+messageID, func() bool {
		output, err := runLiveCommand(workspace, teamupBinary, "chat", "show", messageID, "--json")
		if err != nil {
			return false
		}
		var message liveCodexMailboxDocument
		if err = json.Unmarshal([]byte(output), &message); err != nil {
			t.Fatalf("decode message %s: %v (%s)", messageID, err, output)
		}
		state, err := liveCodexMailboxState(message, messageID, memberID)
		if err != nil || state == "closed" {
			t.Fatalf("message %s cannot satisfy acknowledgment: state=%q err=%v (%s)", messageID, state, err, output)
		}
		return state == "acknowledged"
	})
}

// Decision: witness the real queue command, then start a separate reading turn.
// Serves: queued-only submission is not an idle-wake or message-reading claim.
// Evidence: the connector consumes this exact CLI receipt; App Server starts
// the explicit turn. Alternative: waiting for an unsolicited turn assumes a
// capability the BYOC route does not promise. Cost: one forwarding executable
// in the disposable project; only queue stdout is observed, never fabricated.
func installLiveCodexQueueObserver(t *testing.T, artifacts, realBinary, logPath string) string {
	t.Helper()
	directory := filepath.Join(artifacts, "queue-observer")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "codex")
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	// MCP forwards only its declared environment. Embed quoted fixture paths
	// instead of relying on test-only variables reaching the connector child.
	script := "#!/bin/sh\nreal=" + quote(realBinary) + "\nlog=" + quote(logPath) + `
if [ "$1" != "queue" ]; then
    exec "$real" "$@"
fi
output_file="$log.stdout.$$"
trap 'rm -f -- "$output_file"' EXIT
"$real" "$@" > "$output_file"
result=$?
cat -- "$output_file"
if [ "$result" -eq 0 ]; then
    cat -- "$output_file" >> "$log"
fi
exit "$result"
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func liveCodexQueueObserved(log, threadID string) bool {
	const prefix = "Queued message "
	suffix := " for thread " + threadID + "."
	for line := range strings.SplitSeq(log, "\n") {
		if strings.HasPrefix(line, prefix) && strings.HasSuffix(line, suffix) {
			id := strings.TrimSuffix(strings.TrimPrefix(line, prefix), suffix)
			if id != "" && len(strings.Fields(id)) == 1 && strings.TrimSpace(id) == id {
				return true
			}
		}
	}
	return false
}

func assertLiveCodexMailboxHistory(t *testing.T, ctx context.Context, controller interface {
	Read(context.Context, string, bool) (codex.Thread, error)
}, threadID string, message liveCodexMailboxDocument) {
	t.Helper()
	thread, err := controller.Read(ctx, threadID, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = checkLiveCodexMailboxHistory(thread, threadID, message); err != nil {
		t.Fatal(err)
	}
}

// Decision: distinguish native user input from completed inbox tool results.
// Serves: prove content-free waking and reading of this exact mailbox entry.
// Evidence: ThreadRead's userMessage and mcpToolCall items have distinct types.
// Alternative: searching all history would count pushed bodies or arguments as
// reading. Cost: a structural assertion; repeated wakes and reads are allowed.
func checkLiveCodexMailboxHistory(thread codex.Thread, threadID string, message liveCodexMailboxDocument) error {
	if thread.ID != threadID || message.ID == "" || message.Content.Text == "" {
		return fmt.Errorf("native history or mailbox identity is missing/mismatched")
	}
	wake, read := false, false
	for _, turn := range thread.Turns {
		var items []json.RawMessage
		if err := json.Unmarshal(turn.Items, &items); err != nil {
			return fmt.Errorf("decode native turn %s: %w", turn.ID, err)
		}
		for _, rawItem := range items {
			var header struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(rawItem, &header); err != nil {
				return err
			}
			if header.Type != "userMessage" && header.Type != "mcpToolCall" {
				continue
			}
			var item struct {
				Type    string          `json:"type"`
				Server  string          `json:"server"`
				Tool    string          `json:"tool"`
				Status  string          `json:"status"`
				Error   json.RawMessage `json:"error"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				Result struct {
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"result"`
			}
			if err := json.Unmarshal(rawItem, &item); err != nil {
				return err
			}
			switch item.Type {
			case "userMessage":
				for _, part := range item.Content {
					if strings.Contains(part.Text, message.Content.Text) || (message.Marker != "" && strings.Contains(part.Text, message.Marker)) {
						return fmt.Errorf("mailbox body %s was pushed as native user input", message.ID)
					}
					isWake := strings.Contains(part.Text, "Teamup: ") && strings.Contains(part.Text, "Read inbox.")
					// A prompt-driven read cannot prove that this priority
					// message's wake arrived; its exact ID must be hinted.
					if message.Priority == "priority" {
						isWake = isWake && liveCodexPriorityWakeNames(part.Text, message.ID)
					}
					wake = wake || isWake
				}
			case "mcpToolCall":
				if item.Server != "teamup" || item.Tool != "inbox" || item.Status != "completed" || (len(item.Error) != 0 && string(item.Error) != "null") {
					continue
				}
				for _, part := range item.Result.Content {
					read = read || (part.Type == "text" && strings.Contains(part.Text, "["+message.ID+"]") && strings.Contains(part.Text, message.Content.Text))
				}
			}
		}
	}
	if !wake || !read {
		return fmt.Errorf("native history for %s: content-free wake=%t, completed inbox reading=%t", message.ID, wake, read)
	}
	return nil
}

func liveCodexPriorityWakeNames(text, messageID string) bool {
	_, ids, found := strings.Cut(text, "; priority IDs: ")
	if !found {
		return false
	}
	ids, _, _ = strings.Cut(ids, ";")
	ids, _, _ = strings.Cut(ids, ". Read inbox.")
	for id := range strings.SplitSeq(ids, ", ") {
		if id == messageID {
			return true
		}
	}
	return false
}
