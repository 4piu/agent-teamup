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
	InputID           string         `json:"input_id,omitempty"`
	StartMode         string         `json:"start_mode,omitempty"`
	NativeOutcome     string         `json:"native_outcome,omitempty"`
	AfterIndex        int            `json:"after_index,omitempty"`
	Limit             int            `json:"limit,omitempty"`
	Gate              string         `json:"gate,omitempty"`
	DeliveryID        string         `json:"delivery_id,omitempty"`
	Available         *bool          `json:"available,omitempty"`
	ActiveTurn        *bool          `json:"active_turn,omitempty"`
	FinishMode        string         `json:"finish_mode,omitempty"`
	ChannelID         string         `json:"channel_id,omitempty"`
	RecipientMemberID string         `json:"recipient_member_id,omitempty"`
	Text              string         `json:"text,omitempty"`
}

type controlEnvelope struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	Subject   string          `json:"subject"`
	OK        *bool           `json:"ok,omitempty"`
	Event     string          `json:"event,omitempty"`
	Gate      string          `json:"gate,omitempty"`
	Delivery  string          `json:"delivery_id,omitempty"`
	InputID   string          `json:"input_id,omitempty"`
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

func validateCommandFields(line []byte, command controlCommand) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil {
		return err
	}
	allowed := map[string]bool{"request_id": true, "subject": true, "command": true}
	required := map[string]bool{"request_id": true, "subject": true, "command": true}
	switch command.Command {
	case "attach", "reconnect":
		allowed["display_name"], required["display_name"] = true, true
	case "publish_status":
		allowed["status"], required["status"] = true, true
		allowed["native_support"], required["native_support"] = true, true
		allowed["reason"] = true
	case "pause", "release":
		allowed["gate"], required["gate"] = true, true
		allowed["delivery_id"] = true
	case "set_native":
		allowed["available"], allowed["active_turn"], allowed["finish_mode"] = true, true, true
		allowed["start_mode"], allowed["native_outcome"] = true, true
		if _, haveAvailable := fields["available"]; !haveAvailable {
			if _, haveTurn := fields["active_turn"]; !haveTurn {
				if _, haveMode := fields["finish_mode"]; !haveMode {
					if _, ok := fields["start_mode"]; !ok {
						if _, ok := fields["native_outcome"]; !ok {
							return errors.New("set_native requires native state or response mode")
						}
					}
				}
			}
		}
		for _, name := range []string{"available", "active_turn", "finish_mode", "start_mode", "native_outcome"} {
			if value, supplied := fields[name]; supplied && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
				return fmt.Errorf("field %q cannot be null", name)
			}
		}
	case "race_start":
		allowed["delivery_id"], required["delivery_id"] = true, true
	case "replay_finish":
		allowed["input_id"], required["input_id"] = true, true
	case "ledger_messages":
		allowed["input_id"], required["input_id"] = true, true
		allowed["after_index"], allowed["limit"] = true, true
	case "send_message":
		for _, name := range []string{"channel_id", "recipient_member_id", "text"} {
			allowed[name], required[name] = true, true
		}
	case "close", "crash", "ledger", "terminate":
	default:
		return fmt.Errorf("unknown control command %q", command.Command)
	}
	for name := range fields {
		if !allowed[name] {
			return fmt.Errorf("field %q is not accepted by command %q", name, command.Command)
		}
	}
	for name := range required {
		value, ok := fields[name]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("field %q is required by command %q", name, command.Command)
		}
	}
	if command.Command == "publish_status" {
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
	}
	if command.Command == "send_message" {
		if !publicFixtureID("chn", command.ChannelID) || !publicFixtureID("mem", command.RecipientMemberID) ||
			command.Text == "" || len(command.Text) > 4096 || !utf8.ValidString(command.Text) {
			return errors.New("invalid send_message fields")
		}
	}
	return nil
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
