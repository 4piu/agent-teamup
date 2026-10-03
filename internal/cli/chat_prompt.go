package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func requireChatInputs(options chatOptions) error {
	if options.command == "send" {
		if one(options, "channel") == "" || len(options.values["to"]) == 0 || one(options, "text") == "" && one(options, "text-file") == "" {
			return errors.New("send requires --channel, at least one --to, and --text or --text-file outside an interactive terminal")
		}
	}
	if options.command == "clear-queue" {
		if one(options, "recipient") == "" {
			return errors.New("clear-queue requires --recipient outside an interactive terminal")
		}
		if one(options, "yes") == "" {
			return errors.New("clear-queue requires --yes outside an interactive terminal")
		}
	}
	return nil
}

func defaultPriority(options chatOptions) string {
	if value := one(options, "priority"); value != "" {
		return value
	}
	return "normal"
}

func (client *chatAPIClient) resolveSendTimeout(ctx context.Context, handle string) error {
	snapshot, err := client.getObject(ctx, "/v1/snapshot", handle)
	if err != nil {
		return err
	}
	budget, ok := numberInt64(snapshot["send_wait_timeout_ms"])
	// Converting an invalid or overflowing duration must not shorten the server's budget.
	if !ok || budget <= 0 || budget > int64((time.Duration(1<<63-1)-chatRequestTimeout)/time.Millisecond) {
		return errors.New("local API snapshot has an invalid send_wait_timeout_ms")
	}
	client.sendTimeout = time.Duration(budget)*time.Millisecond + chatRequestTimeout
	return nil
}

func (client *chatAPIClient) prepareChat(ctx context.Context, options *chatOptions, session chatSession, input io.Reader, output io.Writer, interactive bool) error {
	if !interactive {
		return requireChatInputs(*options)
	}
	if options.command != "send" && options.command != "clear-queue" {
		return nil
	}
	reader := bufio.NewReader(input)
	if options.command == "send" && one(*options, "channel") == "" {
		result, err := client.getObject(ctx, "/v1/channels", session.Handle)
		if err != nil {
			return err
		}
		channels := activeChatChoices(result["channels"], false)
		id, err := promptChatChoice(reader, output, channels, "Channel", false)
		if err != nil {
			return err
		}
		options.values["channel"] = []string{id[0]}
	}
	selector := "to"
	if options.command == "clear-queue" {
		selector = "recipient"
	}
	if len(options.values[selector]) == 0 {
		result, err := client.getObject(ctx, "/v1/members", session.Handle)
		if err != nil {
			return err
		}
		members := activeChatChoices(result["members"], options.command == "clear-queue")
		ids, err := promptChatChoice(reader, output, members, "Recipient", options.command == "send")
		if err != nil {
			return err
		}
		options.values[selector] = ids
	}
	if options.command == "send" {
		if one(*options, "priority") == "" {
			_, _ = io.WriteString(output, "Priority: [1] normal (queue)  [2] priority (best-effort steer)\nChoice [1]: ")
			line, err := readChatPromptLine(reader)
			if err != nil {
				return err
			}
			switch strings.TrimSpace(line) {
			case "", "1":
				options.values["priority"] = []string{"normal"}
			case "2":
				options.values["priority"] = []string{"priority"}
			default:
				return errors.New("choose priority 1 or 2")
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
	}
	// Queue confirmation must use the same buffered reader as recipient selection.
	if options.command == "clear-queue" && one(*options, "yes") == "" {
		if err := confirmQueueClear(reader, output, one(*options, "recipient")); err != nil {
			return err
		}
		options.values["yes"] = []string{"true"}
	}
	return nil
}

func activeChatChoices(value any, agentsOnly bool) []map[string]any {
	items, _ := value.([]any)
	choices := make([]map[string]any, 0, len(items))
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if agentsOnly && object["kind"] != "agent" {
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
		_, _ = fmt.Fprintf(output, "  [%d] %v (%v; status=%v", index+1, name, choice["id"], choice["status"])
		if paused, ok := choice["delivery_paused"].(bool); ok {
			_, _ = fmt.Fprintf(output, "; paused=%t", paused)
		}
		if reason, ok := choice["reason"].(map[string]any); ok {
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

func confirmQueueClear(reader *bufio.Reader, output io.Writer, recipient string) error {
	_, _ = fmt.Fprintf(output, "Discard all Teamup-held pending input for %s? History is preserved. Executing and native-accepted input are not cancelled. Type yes: ", recipient)
	line, err := readChatPromptLine(reader)
	if err != nil {
		return err
	}
	if strings.TrimSpace(line) != "yes" {
		return errors.New("queue clearing was not confirmed")
	}
	return nil
}

func (client *chatAPIClient) clearQueue(ctx context.Context, options chatOptions, session chatSession, input io.Reader, output io.Writer) (map[string]any, error) {
	if one(options, "yes") == "" {
		if err := confirmQueueClear(bufio.NewReader(input), output, one(options, "recipient")); err != nil {
			return nil, err
		}
	}
	key := one(options, "idempotency-key")
	if key == "" {
		var err error
		key, err = newCLIIdempotencyKey()
		if err != nil {
			return nil, err
		}
	}
	var data []byte
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		data, _, err = client.request(ctx, http.MethodPost, "/v1/members/"+url.PathEscape(one(options, "recipient"))+"/queue:clear", []byte(`{}`), session.Handle, map[string]string{"Idempotency-Key": key})
		if !errors.Is(err, errLocalAPITransport) {
			break
		}
	}
	if err != nil {
		return nil, chatMutationError("clear-queue", key, err)
	}
	var result map[string]any
	if err := decodeJSONObject(data, &result); err != nil {
		return nil, errors.New("local API returned invalid queue-clear JSON")
	}
	result["idempotency_key"] = key
	return result, nil
}

func chatMutationError(operation, key string, err error) error {
	if !errors.Is(err, errLocalAPITransport) {
		return err
	}
	return &cliAPIError{Code: "outcome_unknown", Message: fmt.Sprintf("%s response could not be confirmed; inspect current state or retry the identical request with --idempotency-key %s. Do not use a new key to retry this operation", operation, key)}
}
