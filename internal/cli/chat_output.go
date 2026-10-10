package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

func writeChatOutput(writer io.Writer, command string, value any, jsonOutput bool) error {
	if jsonOutput {
		encoder := json.NewEncoder(writer)
		encoder.SetEscapeHTML(false)
		return encoder.Encode(value)
	}
	object, _ := value.(map[string]any)
	switch command {
	case "members":
		return writeHumanMembers(writer, object["members"])
	case "channels":
		return writeHumanCollection(writer, object["channels"], []string{"id", "status", "global", "name"})
	case "delete-channel":
		_, err := fmt.Fprintf(writer, "Deleted channel %v and its Teamup-local history.\n", object["channel_id"])
		return err
	case "snapshot":
		project, _ := object["project"].(map[string]any)
		_, err := fmt.Fprintf(writer, "Project %v at durable sequence %v: %d members, %d channels\n", project["project_id"], object["through_sequence"], arrayLength(object["members"]), arrayLength(object["channels"]))
		return err
	case "history", "inbox":
		return writeHumanMessages(writer, object["messages"])
	case "show":
		return writeHumanMessage(writer, object)
	case "acknowledge":
		_, err := fmt.Fprintf(writer, "Acknowledged through sequence %v\n", object["through_sequence"])
		return err
	case "send":
		message, _ := object["message"].(map[string]any)
		if _, err := fmt.Fprintf(writer, "Stored %v at sequence %v (idempotency key %v)\n", message["id"], message["accepted_sequence"], object["idempotency_key"]); err != nil {
			return err
		}
		return writeHumanRecipientResults(writer, object["recipient_results"])
	case "deliveries":
		return writeHumanDeliveries(writer, object["deliveries"])
	case "delivery":
		return writeHumanDelivery(writer, object)
	case "redeliver":
		delivery, _ := object["delivery"].(map[string]any)
		if err := writeHumanDelivery(writer, delivery); err != nil {
			return err
		}
		_, err := fmt.Fprintf(writer, "Idempotency key: %v\n", object["idempotency_key"])
		return err
	case "dismiss":
		member, _ := object["member"].(map[string]any)
		cleanup, _ := object["cleanup"].(map[string]any)
		replayed := ""
		if value, _ := object["replayed"].(bool); value {
			replayed = " (replayed: this exact request was already recorded)"
		}
		_, err := fmt.Fprintf(writer, "%v: member %v is %v; dismissal %v; cleanup %v%s\n", object["result"], member["id"], member["membership"], object["dismissal_id"], cleanup["state"], replayed)
		return err
	case "settings":
		rejoin := "off"
		if allowed, _ := object["allow_dismissed_rejoin"].(bool); allowed {
			rejoin = "on"
		}
		_, err := fmt.Fprintf(writer, "Room settings (revision %v): dismissed conversations may rejoin as new members: %s\n", object["revision"], rejoin)
		return err
	case "clear-queue":
		_, err := fmt.Fprintf(writer, "Cleared %v pending deliveries for %v; excluded %v executing deliveries. History and native-accepted input are preserved.\nIdempotency key: %v\n", object["cancelled_count"], object["member_id"], object["excluded_executing_count"], object["idempotency_key"])
		return err
	}
	return errors.New("unsupported chat output")
}

func writeHumanDeliveries(writer io.Writer, value any) error {
	items, _ := value.([]any)
	for _, item := range items {
		object, _ := item.(map[string]any)
		if err := writeHumanDelivery(writer, object); err != nil {
			return err
		}
	}
	return nil
}

func writeHumanDelivery(writer io.Writer, delivery map[string]any) error {
	terminal := ""
	if reason, ok := delivery["reason"].(map[string]any); ok {
		terminal = fmt.Sprintf(" reason=%v: %v", reason["code"], reason["summary"])
	}
	_, err := fmt.Fprintf(writer, "%v priority=%v state=%v revision=%v recipient=%v%s\n",
		delivery["id"], delivery["priority"],
		delivery["state"], delivery["revision"], delivery["recipient_member_id"], terminal)
	return err
}

func writeHumanMembers(writer io.Writer, value any) error {
	items, _ := value.([]any)
	for _, item := range items {
		member, _ := item.(map[string]any)
		if _, err := fmt.Fprintf(writer, "%v %v (%v) membership=%v status=%v paused=%v", member["id"], member["display_name"], member["kind"], member["membership"], member["status"], member["delivery_paused"]); err != nil {
			return err
		}
		// Control mode applies to agents only; humans omit it.
		if control, ok := member["control_mode"]; ok && control != nil {
			if _, err := fmt.Fprintf(writer, " control=%v", control); err != nil {
				return err
			}
		}
		if reason, ok := member["reason"].(map[string]any); ok {
			if _, err := fmt.Fprintf(writer, " reason=%v: %v", reason["code"], reason["summary"]); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(writer, "\n"); err != nil {
			return err
		}
	}
	return nil
}

func writeHumanRecipientResults(writer io.Writer, value any) error {
	items, _ := value.([]any)
	for _, item := range items {
		result, _ := item.(map[string]any)
		recipient, _ := result["recipient"].(map[string]any)
		if _, err := fmt.Fprintf(writer, "  %v: %v (status=%v; paused=%v", result["recipient_member_id"], result["disposition"], recipient["status"], recipient["delivery_paused"]); err != nil {
			return err
		}
		if result["queue_location"] != nil {
			if _, err := fmt.Fprintf(writer, "; queue=%v", result["queue_location"]); err != nil {
				return err
			}
		}
		if priority, ok := result["priority_result"].(map[string]any); ok {
			if _, err := fmt.Fprintf(writer, "; priority=%v/%v", priority["action"], priority["outcome"]); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(writer, ")"); err != nil {
			return err
		}
		if reason, ok := result["reason"].(map[string]any); ok {
			if _, err := fmt.Fprintf(writer, " %v: %v", reason["code"], reason["summary"]); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(writer, "\n"); err != nil {
			return err
		}
	}
	return nil
}

func writeHumanCollection(writer io.Writer, value any, fields []string) error {
	items, _ := value.([]any)
	for _, item := range items {
		object, _ := item.(map[string]any)
		for index, field := range fields {
			if index != 0 {
				_, _ = io.WriteString(writer, "\t")
			}
			_, _ = fmt.Fprint(writer, object[field])
		}
		if _, err := io.WriteString(writer, "\n"); err != nil {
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
