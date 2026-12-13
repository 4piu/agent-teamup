package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/4piu/agent-teamup/internal/connectorprotocol"
)

func writeChatOutput(writer io.Writer, command string, value any, jsonOutput bool) error {
	if jsonOutput {
		encoder := json.NewEncoder(writer)
		encoder.SetEscapeHTML(false)
		return encoder.Encode(value)
	}
	object, _ := value.(map[string]any)
	switch command {
	case "presence":
		status, _ := object["human_status"].(map[string]any)
		_, err := fmt.Fprintf(writer, "Your status: %v\n", status["state"])
		return err
	case "attachments":
		return writeHumanAttachments(writer, object)
	case "remove-attachment":
		return writeHumanRemovedAttachments(writer, object)
	case "members":
		return writeHumanMembers(writer, object["members"])
	case "channels":
		return writeHumanChannels(writer, object["channels"])
	case "delete-channel":
		_, err := fmt.Fprintf(writer, "Deleted channel %v and its Teamup-local history.\n", object["channel_id"])
		return err
	case "snapshot":
		project, _ := object["project"].(map[string]any)
		_, err := fmt.Fprintf(writer, "Project %v at durable sequence %v: %d members, %d channels\n", project["project_id"], object["through_sequence"], arrayLength(object["members"]), arrayLength(object["channels"]))
		return err
	case "history":
		return writeHumanMessages(writer, object["messages"])
	case "inbox":
		return writeHumanInbox(writer, object)
	case "show":
		if err := writeHumanMessage(writer, object); err != nil {
			return err
		}
		return writeHumanReadState(writer, object["read_state"])
	case "seen":
		return writeHumanSeen(writer, object["items"])
	case "send":
		message, _ := object["message"].(map[string]any)
		replayed := ""
		if value, _ := object["idempotency_replayed"].(bool); value {
			replayed = " (replayed: this exact send was already admitted)"
		}
		if _, err := fmt.Fprintf(writer, "Sent %v at sequence %v (retry key %v)%s\n", message["id"], message["accepted_sequence"], object["idempotency_key"], replayed); err != nil {
			return err
		}
		return writeHumanReadState(writer, message["read_state"])
	case "dismiss":
		member, _ := object["member"].(map[string]any)
		command := ""
		if id, ok := object["command_id"].(string); ok && id != "" {
			command = "; command " + id
		}
		replayed := ""
		if value, _ := object["replayed"].(bool); value {
			replayed = " (replayed: this exact request was already recorded)"
		}
		_, err := fmt.Fprintf(writer, "%v: member %v is %v; dismissal %v%s%s\n", object["result"], member["id"], member["membership"], object["dismissal_id"], command, replayed)
		return err
	}
	return errors.New("unsupported chat output")
}

func writeHumanMembers(writer io.Writer, value any) error {
	return writeHumanMembersAt(writer, value, time.Now())
}

func humanActivityStatus(activity map[string]any) string {
	if activity["status"] == "unknown" && activity["observed_at"] == nil {
		return "Not reported yet"
	}
	return fmt.Sprint(activity["status"])
}

// writeHumanReadState prints each recipient's mailbox state. A message from
// before read tracking has none, and shows nothing.
func writeHumanReadState(writer io.Writer, value any) error {
	items, _ := value.([]any)
	for _, item := range items {
		entry, _ := item.(map[string]any)
		detail := "not seen"
		if at, ok := entry["seen_at"].(string); ok && at != "" {
			detail = "seen at " + at
		}
		if at, ok := entry["replied_at"].(string); ok && at != "" {
			detail += "; replied at " + at
		} else if entry["reply_state"] == "reminded" || entry["reply_state"] == "notified" {
			detail += "; overdue"
		}
		if _, err := fmt.Fprintf(writer, "  %v: %s\n", entry["member_id"], detail); err != nil {
			return err
		}
	}
	return nil
}

func writeHumanInbox(writer io.Writer, page map[string]any) error {
	messages, _ := page["messages"].([]any)
	for _, item := range messages {
		message, _ := item.(map[string]any)
		content, _ := message["content"].(map[string]any)
		if _, err := fmt.Fprintf(writer, "[%v] %v %v from %v in %v (%v): %v\n", message["accepted_sequence"], message["id"], message["created_at"], message["sender_member_id"], message["channel_id"], message["priority"], content["text"]); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(writer, "Unseen: %v (%v urgent)\n", page["unseen_total"], page["unseen_urgent"]); err != nil {
		return err
	}
	if more, _ := page["has_more"].(bool); more {
		channel := ""
		if value, ok := page["channel_filter"].(string); ok {
			channel = " --channel " + value
		}
		if _, err := fmt.Fprintf(writer, "More unseen messages follow: teamup inbox --after %v%s\n", page["next_after_sequence"], channel); err != nil {
			return err
		}
	}
	return nil
}

func writeHumanSeen(writer io.Writer, value any) error {
	items, _ := value.([]any)
	for _, item := range items {
		entry, _ := item.(map[string]any)
		var line string
		switch entry["state"] {
		case "seen":
			line = fmt.Sprintf("%v: seen at %v", entry["id"], entry["seen_at"])
		case "not_found":
			line = fmt.Sprintf("%v: not among your messages", entry["id"])
		default:
			line = fmt.Sprintf("%v: %v", entry["id"], entry["state"])
		}
		if _, err := fmt.Fprintln(writer, line); err != nil {
			return err
		}
	}
	return nil
}

func arrayLength(value any) int { values, _ := value.([]any); return len(values) }

func writeHumanMessages(writer io.Writer, value any) error {
	items, _ := value.([]any)
	for _, item := range items {
		object, _ := item.(map[string]any)
		if err := writeHumanMessage(writer, object); err != nil {
			return err
		}
	}
	return nil
}

func writeHumanMessage(writer io.Writer, message map[string]any) error {
	content, _ := message["content"].(map[string]any)
	_, err := fmt.Fprintf(writer, "[%v] %v %v -> %v: %v\n", message["accepted_sequence"], message["id"], message["sender_member_id"], message["recipient_member_ids"], content["text"])
	return err
}

func chatUsageError(stderr io.Writer, jsonOutput bool, message string) int {
	writeChatDiagnostic(stderr, jsonOutput, "usage_error", message)
	return ExitUsage
}

func chatRuntimeError(stderr io.Writer, jsonOutput bool, err error) int {
	if !jsonOutput && writePendingTurnOnFileError(stderr, err) {
		return ExitFailure
	}
	code, message := "command_failed", err.Error()
	var apiErr *cliAPIError
	if errors.As(err, &apiErr) {
		code, message = apiErr.Code, apiErr.Message
	}
	var tooOld *connectorprotocol.RoomTooOldError
	if errors.As(err, &tooOld) {
		// The user line names no numbers; the protocol numbers follow as detail.
		code = "room_too_old"
		if jsonOutput {
			_ = json.NewEncoder(stderr).Encode(map[string]any{"error": map[string]string{"code": code, "message": message, "detail": tooOld.Diagnostic()}})
		} else {
			_, _ = fmt.Fprintf(stderr, "teamup: %s\nteamup: detail: %s\n", message, tooOld.Diagnostic())
		}
		return ExitFailure
	}
	writeChatDiagnostic(stderr, jsonOutput, code, message)
	return ExitFailure
}

func writeChatDiagnostic(stderr io.Writer, jsonOutput bool, code, message string) {
	if jsonOutput {
		_ = json.NewEncoder(stderr).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
		return
	}
	_, _ = fmt.Fprintf(stderr, "teamup: %s\n", message)
}
