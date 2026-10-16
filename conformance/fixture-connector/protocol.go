package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

const maxControlLineBytes = 64 << 10

var (
	requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)
	subjectPattern   = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)
)

type controlCommand struct {
	RequestID         string         `json:"request_id"`
	Subject           string         `json:"subject"`
	Command           string         `json:"command"`
	DisplayName       string         `json:"display_name,omitempty"`
	Status            string         `json:"status,omitempty"`
	NativeSupport     *nativeSupport `json:"native_support,omitempty"`
	Reason            *fixtureReason `json:"reason,omitempty"`
	WakeMode          string         `json:"wake_mode,omitempty"`
	Gate              string         `json:"gate,omitempty"`
	Available         *bool          `json:"available,omitempty"`
	ActiveTurn        *bool          `json:"active_turn,omitempty"`
	ChannelID         string         `json:"channel_id,omitempty"`
	RecipientMemberID string         `json:"recipient_member_id,omitempty"`
	Text              string         `json:"text,omitempty"`
	Priority          string         `json:"priority,omitempty"`
	ReplyToMessageID  string         `json:"reply_to_message_id,omitempty"`
	IdempotencyKey    string         `json:"idempotency_key,omitempty"`
	LoseResponse      *bool          `json:"lose_response,omitempty"`
	AfterSequence     *int64         `json:"after_sequence,omitempty"`
	Limit             *int           `json:"limit,omitempty"`
	ID                string         `json:"id,omitempty"`
	IDs               []string       `json:"ids,omitempty"`
}

type controlEnvelope struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	Subject   string          `json:"subject"`
	OK        *bool           `json:"ok,omitempty"`
	Event     string          `json:"event,omitempty"`
	Gate      string          `json:"gate,omitempty"`
	Kind      string          `json:"kind,omitempty"`
	Boundary  *string         `json:"boundary,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *controlError   `json:"error,omitempty"`
}

type controlError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type controlWriter struct {
	mu     sync.Mutex
	writer io.Writer
}

func (writer *controlWriter) write(value controlEnvelope) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	// The limit covers the JSON payload; the one NDJSON delimiter byte is not
	// part of the line payload and is permitted in addition to the limit.
	if len(data) > maxControlLineBytes {
		return errors.New("control response exceeds line limit")
	}
	writer.mu.Lock()
	defer writer.mu.Unlock()
	_, err = writer.writer.Write(append(data, '\n'))
	return err
}

func decodeControlLine(line []byte) (controlCommand, error) {
	if len(line) == 0 || len(line) > maxControlLineBytes || !utf8.Valid(line) {
		return controlCommand{}, errors.New("invalid control line size or encoding")
	}
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return controlCommand{}, errors.New("empty control line")
	}
	if err := rejectDuplicateNames(line); err != nil {
		return controlCommand{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	var command controlCommand
	if err := decoder.Decode(&command); err != nil {
		return controlCommand{}, fmt.Errorf("decode control command: %w", err)
	}
	if err := ensureJSONEOF(decoder); err != nil {
		return controlCommand{}, err
	}
	if !requestIDPattern.MatchString(command.RequestID) || !subjectPattern.MatchString(command.Subject) {
		return controlCommand{}, errors.New("invalid request_id or subject")
	}
	if err := validateCommandFields(line, command); err != nil {
		return controlCommand{}, err
	}
	return command, nil
}

// Wake routes a subject can simulate. An empty mode is derived from the
// published native support (start, else queue, else pull-only).
var validWakeModes = map[string]bool{"wakes_idle": true, "queued_only": true, "pull_only": true}

// maxAcknowledgeIDs mirrors the public pagination maximum for one request.
const maxAcknowledgeIDs = 100

func validateCommandFields(line []byte, command controlCommand) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil {
		return err
	}
	allowed := map[string]bool{"request_id": true, "subject": true, "command": true}
	required := map[string]bool{"request_id": true, "subject": true, "command": true}
	// Optional fields other than publish_status.reason are never null.
	optional := func(names ...string) {
		for _, name := range names {
			allowed[name] = true
		}
	}
	switch command.Command {
	case "attach", "reconnect":
		allowed["display_name"], required["display_name"] = true, true
	case "publish_status":
		allowed["status"], required["status"] = true, true
		allowed["native_support"], required["native_support"] = true, true
		optional("reason", "wake_mode")
	case "pause", "release":
		allowed["gate"], required["gate"] = true, true
	case "set_native":
		optional("available", "active_turn", "wake_mode")
		if _, ok := fields["available"]; !ok {
			if _, ok := fields["active_turn"]; !ok {
				if _, ok := fields["wake_mode"]; !ok {
					return errors.New("set_native requires native state or a wake mode")
				}
			}
		}
	case "send_message":
		for _, name := range []string{"channel_id", "recipient_member_id", "text"} {
			allowed[name], required[name] = true, true
		}
		optional("priority", "reply_to_message_id", "idempotency_key", "lose_response")
	case "read_inbox":
		optional("after_sequence", "channel_id", "limit")
	case "read_message":
		allowed["id"], required["id"] = true, true
	case "acknowledge":
		allowed["ids"], required["ids"] = true, true
		optional("lose_response")
	case "read_summary", "close", "crash", "ledger", "terminate":
	default:
		return fmt.Errorf("unknown control command %q", command.Command)
	}
	for name, value := range fields {
		if !allowed[name] {
			return fmt.Errorf("field %q is not accepted by command %q", name, command.Command)
		}
		if name != "reason" && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("field %q cannot be null", name)
		}
	}
	for name := range required {
		if _, ok := fields[name]; !ok {
			return fmt.Errorf("field %q is required by command %q", name, command.Command)
		}
	}
	if _, ok := fields["wake_mode"]; ok && !validWakeModes[command.WakeMode] {
		return errors.New("invalid wake_mode")
	}
	switch command.Command {
	case "publish_status":
		if command.NativeSupport == nil {
			return errors.New("native_support is required")
		}
		var support map[string]json.RawMessage
		if err := json.Unmarshal(fields["native_support"], &support); err != nil {
			return err
		}
		for _, name := range []string{"start", "queue", "steer", "interrupt"} {
			value, ok := support[name]
			if !ok || string(value) != "true" && string(value) != "false" {
				return fmt.Errorf("native_support.%s must be boolean", name)
			}
		}
		if len(support) != 4 {
			return errors.New("invalid native_support fields")
		}
	case "send_message":
		if !publicFixtureID("chn", command.ChannelID) || !publicFixtureID("mem", command.RecipientMemberID) ||
			command.Text == "" || len(command.Text) > 4096 || !utf8.ValidString(command.Text) {
			return errors.New("invalid send_message fields")
		}
		if _, ok := fields["priority"]; ok && command.Priority != "urgent" && command.Priority != "normal" && command.Priority != "low" {
			return errors.New("invalid send_message priority")
		}
		if _, ok := fields["reply_to_message_id"]; ok && !publicFixtureID("msg", command.ReplyToMessageID) {
			return errors.New("invalid send_message reply_to_message_id")
		}
		if _, ok := fields["idempotency_key"]; ok && !requestIDPattern.MatchString(command.IdempotencyKey) {
			return errors.New("invalid send_message idempotency_key")
		}
	case "read_inbox":
		if command.AfterSequence != nil && *command.AfterSequence < 0 {
			return errors.New("after_sequence must not be negative")
		}
		if command.Limit != nil && *command.Limit < 1 {
			return errors.New("limit must be positive")
		}
		if _, ok := fields["channel_id"]; ok && !publicFixtureID("chn", command.ChannelID) {
			return errors.New("invalid read_inbox channel_id")
		}
	case "read_message":
		if !mailboxItemID(command.ID) {
			return errors.New("read_message id must be a message or notice ID")
		}
	case "acknowledge":
		if len(command.IDs) == 0 || len(command.IDs) > maxAcknowledgeIDs {
			return errors.New("acknowledge requires 1 to 100 explicit IDs")
		}
		for _, id := range command.IDs {
			if !mailboxItemID(id) {
				return errors.New("acknowledge accepts only message or notice IDs")
			}
		}
	}
	return nil
}

func mailboxItemID(value string) bool {
	return publicFixtureID("msg", value) || publicFixtureID("ntc", value)
}

func publicFixtureID(prefix, value string) bool {
	if len(value) != len(prefix)+1+26 || !strings.HasPrefix(value, prefix+"_") {
		return false
	}
	for _, character := range value[len(prefix)+1:] {
		if !strings.ContainsRune("0123456789abcdefghjkmnpqrstvwxyz", character) {
			return false
		}
	}
	return true
}

func readControlLines(reader io.Reader, handle func(controlCommand) error) error {
	scanner := bufio.NewScanner(reader)
	// Scanner excludes the delimiter from Bytes, but needs room to observe it.
	// Two extra bytes also make an over-limit payload reach decodeControlLine,
	// where the boundary has one authoritative check.
	scanner.Buffer(make([]byte, 4096), maxControlLineBytes+2)
	for scanner.Scan() {
		command, err := decodeControlLine(scanner.Bytes())
		if err != nil {
			return err
		}
		if err := handle(command); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read control line: %w", err)
	}
	return nil
}

func ensureJSONEOF(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("trailing JSON value")
		}
		return fmt.Errorf("trailing JSON: %w", err)
	}
	return nil
}

func rejectDuplicateNames(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return scanJSONValue(decoder)
}

func scanJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			nameToken, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := nameToken.(string)
			if !ok {
				return errors.New("object name is not a string")
			}
			if _, duplicate := seen[name]; duplicate {
				return fmt.Errorf("duplicate object name %q", name)
			}
			seen[name] = struct{}{}
			if err := scanJSONValue(decoder); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := scanJSONValue(decoder); err != nil {
				return err
			}
		}
	default:
		return errors.New("unexpected JSON delimiter")
	}
	_, err = decoder.Token()
	return err
}
