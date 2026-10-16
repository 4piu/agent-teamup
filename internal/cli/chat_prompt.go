package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

func requireChatInputs(options chatOptions) error {
	if options.command == "send" {
		if one(options, "channel") == "" || len(options.values["to"]) == 0 || one(options, "text") == "" && one(options, "text-file") == "" {
			return errors.New("send requires --channel, at least one --to, and --text or --text-file outside an interactive terminal")
		}
	}
	return nil
}

func (client *chatAPIClient) prepareChat(ctx context.Context, options *chatOptions, session chatSession, input io.Reader, output io.Writer, interactive bool) error {
	if !interactive {
		return requireChatInputs(*options)
	}
	if options.command != "send" {
		return nil
	}
	reader := bufio.NewReader(input)
	if one(*options, "channel") == "" {
		result, err := client.getObject(ctx, "/v1/channels", session.Handle)
		if err != nil {
			return err
		}
		channels := activeChatChoices(result["channels"])
		id, err := promptChatChoice(reader, output, channels, "Channel", false)
		if err != nil {
			return err
		}
		options.values["channel"] = []string{id[0]}
	}
	if len(options.values["to"]) == 0 {
		result, err := client.getObject(ctx, "/v1/members", session.Handle)
		if err != nil {
			return err
		}
		members := activeChatChoices(result["members"])
		ids, err := promptChatChoice(reader, output, members, "Recipient", true)
		if err != nil {
			return err
		}
		options.values["to"] = ids
	}
	if one(*options, "priority") == "" {
		_, _ = io.WriteString(output, "Priority: [1] normal  [2] urgent (immediate wake)  [3] low (deferred wake)\nChoice [1]: ")
		line, err := readChatPromptLine(reader)
		if err != nil {
			return err
		}
		switch strings.TrimSpace(line) {
		case "", "1":
			options.values["priority"] = []string{"normal"}
		case "2":
			options.values["priority"] = []string{"urgent"}
		case "3":
			options.values["priority"] = []string{"low"}
		default:
			return errors.New("choose priority 1, 2 or 3")
		}
	}
	if one(*options, "text") == "" && one(*options, "text-file") == "" {
		_, _ = io.WriteString(output, "Message (finish with a line containing only .):\n")
		var text strings.Builder
		for {
			line, err := readChatPromptLine(reader)
			if err != nil {
				return err
			}
			if strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r") == "." {
				break
			}
			text.WriteString(line)
			if text.Len() > maxCLITextBytes {
				return errors.New("message text exceeds the supported size")
			}
		}
		if strings.TrimSpace(text.String()) == "" {
			return errors.New("message text cannot be empty")
		}
		options.values["text"] = []string{text.String()}
	}
	if one(*options, "text-file") == "-" {
		text, err := readSendText(*options, reader)
		if err != nil {
			return err
		}
		options.values["text"] = []string{text}
		delete(options.values, "text-file")
	}
	return nil
}

func activeChatChoices(value any) []map[string]any {
	items, _ := value.([]any)
	choices := make([]map[string]any, 0, len(items))
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if membership, ok := object["membership"]; ok && membership != "active" {
			continue
		}
		if object["status"] == "archived" {
			continue
		}
		choices = append(choices, object)
	}
	return choices
}

func promptChatChoice(reader *bufio.Reader, output io.Writer, choices []map[string]any, label string, multiple bool) ([]string, error) {
	if len(choices) == 0 {
		return nil, fmt.Errorf("no selectable %s is available", strings.ToLower(label))
	}
	for index, choice := range choices {
		name := choice["display_name"]
		if name == nil {
			name = choice["name"]
		}
		_, _ = fmt.Fprintf(output, "  [%d] %v (%v", index+1, name, choice["id"])
		if choice["kind"] != nil {
			_, _ = fmt.Fprintf(output, "; presence=%v", choice["presence"])
		} else {
			_, _ = fmt.Fprintf(output, "; status=%v", choice["status"])
		}
		activity, _ := choice["activity"].(map[string]any)
		if activity != nil {
			label := "activity"
			if historical, _ := activity["historical"].(bool); historical {
				label = "last_activity"
			}
			_, _ = fmt.Fprintf(output, "; %s=%s", label, humanActivityStatus(activity))
		}
		if paused, ok := choice["delivery_paused"].(bool); ok {
			_, _ = fmt.Fprintf(output, "; paused=%t", paused)
		}
		if reason, ok := activity["reason"].(map[string]any); ok {
			_, _ = fmt.Fprintf(output, "; %v", reason["summary"])
		}
		_, _ = io.WriteString(output, ")\n")
	}
	_, _ = fmt.Fprintf(output, "%s number", label)
	if multiple {
		_, _ = io.WriteString(output, "s (comma-separated)")
	}
	_, _ = io.WriteString(output, ": ")
	line, err := readChatPromptLine(reader)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(strings.TrimSpace(line), ",")
	if !multiple && len(parts) != 1 {
		return nil, errors.New("choose exactly one recipient")
	}
	result := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		index, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || index < 1 || index > len(choices) {
			return nil, fmt.Errorf("choose a %s number from the list", strings.ToLower(label))
		}
		id, ok := choices[index-1]["id"].(string)
		if !ok || id == "" {
			return nil, errors.New("local API returned an invalid selectable ID")
		}
		if !seen[id] {
			result = append(result, id)
			seen[id] = true
		}
	}
	return result, nil
}

func readChatPromptLine(reader *bufio.Reader) (string, error) {
	line, err := reader.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("interactive input ended before completion: %w", err)
	}
	return line, nil
}

func chatMutationError(operation, key string, err error) error {
	if !errors.Is(err, errLocalAPITransport) {
		return err
	}
	return &cliAPIError{Code: "outcome_unknown", Message: fmt.Sprintf("%s response could not be confirmed; inspect current state or retry the identical request with --idempotency-key %s. Do not use a new key to retry this operation", operation, key)}
}
