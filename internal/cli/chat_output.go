package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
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
	case "status":
		status, _ := object["human_status"].(map[string]any)
		_, err := fmt.Fprintf(writer, "Your status: %v\n", status["state"])
		return err
	case "attachments":
		return writeHumanAttachments(writer, object)
	case "remove-attachment":
		return writeHumanRemovedAttachments(writer, object)
	case "mentions-backfill":
		return writeMentionsBackfill(writer, object)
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
		if _, summary := object["senders"]; summary {
			return writeHumanInboxSummary(writer, object)
		}
		return writeHumanInbox(writer, object)
	case "show":
		if _, notice := object["kind"]; notice {
			return writeHumanNotice(writer, object)
		}
		if err := writeHumanMessage(writer, object); err != nil {
			return err
		}
		return writeHumanReadState(writer, object["read_state"])
	case "acknowledge":
		return writeHumanAcknowledgment(writer, object["items"])
	case "send":
		message, _ := object["message"].(map[string]any)
		replayed := ""
		if value, _ := object["idempotency_replayed"].(bool); value {
			replayed = " (replayed: this exact send was already admitted)"
		}
		if _, err := fmt.Fprintf(writer, "Sent %v at sequence %v (idempotency key %v)%s\n", message["id"], message["accepted_sequence"], object["idempotency_key"], replayed); err != nil {
			return err
		}
		return writeHumanReadState(writer, message["read_state"])
	case "dismiss":
		member, _ := object["member"].(map[string]any)
		cleanup, _ := object["cleanup"].(map[string]any)
		replayed := ""
		if value, _ := object["replayed"].(bool); value {
			replayed = " (replayed: this exact request was already recorded)"
		}
		_, err := fmt.Fprintf(writer, "%v: member %v is %v; dismissal %v; cleanup %v%s\n", object["result"], member["id"], member["membership"], object["dismissal_id"], cleanup["state"], replayed)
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
		var detail string
		switch entry["state"] {
		case "acknowledged":
			detail = fmt.Sprintf(" at %v", entry["acknowledged_at"])
		case "closed":
			detail = fmt.Sprintf(" (%v)", entry["closed_reason"])
		}
		if _, err := fmt.Fprintf(writer, "  %v: %v%s\n", entry["member_id"], entry["state"], detail); err != nil {
			return err
		}
	}
	return nil
}

func writeHumanInbox(writer io.Writer, page map[string]any) error {
	messages, _ := page["messages"].([]any)
	notices, _ := page["notices"].([]any)
	type row struct {
		sequence int64
		write    func() error
	}
	rows := make([]row, 0, len(messages)+len(notices))
	for _, item := range messages {
		message, _ := item.(map[string]any)
		sequence, _ := numberInt64(message["accepted_sequence"])
		rows = append(rows, row{sequence, func() error {
			content, _ := message["content"].(map[string]any)
			_, err := fmt.Fprintf(writer, "[%v] %v %v from %v in %v (%v): %v\n", message["accepted_sequence"], message["id"], message["created_at"], message["sender_member_id"], message["channel_id"], message["priority"], content["text"])
			return err
		}})
	}
	for _, item := range notices {
		notice, _ := item.(map[string]any)
		sequence, _ := numberInt64(notice["sequence"])
		rows = append(rows, row{sequence, func() error { return writeHumanNotice(writer, notice) }})
	}
	// The page is one ascending sequence split by kind; print it merged.
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].sequence < rows[j].sequence })
	for _, row := range rows {
		if err := row.write(); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(writer, "Unread: %v (%v priority, %v notices)\n", page["unread_total"], page["unread_priority"], page["unread_notices"]); err != nil {
		return err
	}
	if more, _ := page["has_more"].(bool); more {
		channel := ""
		if value, ok := page["channel_filter"].(string); ok {
			channel = " --channel " + value
		}
		if _, err := fmt.Fprintf(writer, "More unread items follow: teamup chat inbox --after %v%s\n", page["next_after_sequence"], channel); err != nil {
			return err
		}
	}
	return nil
}

func writeHumanInboxSummary(writer io.Writer, summary map[string]any) error {
	if _, err := fmt.Fprintf(writer, "Unread: %v (%v priority, %v notices)\n", summary["unread_total"], summary["unread_priority"], summary["unread_notices"]); err != nil {
		return err
	}
	senders, _ := summary["senders"].([]any)
	for _, item := range senders {
		sender, _ := item.(map[string]any)
		if _, err := fmt.Fprintf(writer, "  from %v (%v)\n", sender["label"], sender["member_id"]); err != nil {
			return err
		}
	}
	priority, _ := summary["priority_ids"].([]any)
	for _, id := range priority {
		if _, err := fmt.Fprintf(writer, "  priority %v\n", id); err != nil {
			return err
		}
	}
	if more, _ := summary["more"].(bool); more {
		if _, err := io.WriteString(writer, "  (more not shown; read teamup chat inbox)\n"); err != nil {
			return err
		}
	}
	return nil
}

// writeHumanNotice prints a private notice. Its body is a self-contained copy,
// since the message it reports may be gone.
func writeHumanNotice(writer io.Writer, notice map[string]any) error {
	body, _ := notice["body"].(map[string]any)
	_, err := fmt.Fprintf(writer, "[%v] %v %v notice %v (%v): message %v to %v (%v) in #%v closed: %v; excerpt: %v\n",
		notice["sequence"], notice["id"], notice["created_at"], notice["kind"], notice["state"],
		body["message_id"], body["recipient_label"], body["recipient_member_id"], body["channel_name"], body["closed_reason"], body["excerpt"])
	return err
}

func writeHumanAcknowledgment(writer io.Writer, value any) error {
	items, _ := value.([]any)
	for _, item := range items {
		entry, _ := item.(map[string]any)
		var line string
		switch entry["state"] {
		case "acknowledged":
			line = fmt.Sprintf("%v: acknowledged at %v", entry["id"], entry["acknowledged_at"])
		case "closed":
			line = fmt.Sprintf("%v: closed (%v); not acknowledged", entry["id"], entry["closed_reason"])
		case "not_found":
			line = fmt.Sprintf("%v: not found in your mailbox", entry["id"])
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
