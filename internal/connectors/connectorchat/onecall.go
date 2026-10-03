package connectorchat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

const MaximumToolInputBytes = 1 << 20

// ToolRoom is the provider-neutral room surface used by connectors whose
// harness invokes one isolated Teamup operation at a time.
type ToolRoom interface {
	Attachment() Attachment
	AcknowledgeInitialInstructions() Attachment
	Connected() bool
	Snapshot(context.Context) (map[string]any, error)
	History(context.Context, HistoryRequest, bool) (map[string]any, error)
	Send(context.Context, SendRequest) (map[string]any, error)
	Acknowledge(context.Context, int64) (map[string]any, error)
	TakeInstructionUpdates() []Instruction
	Close(context.Context) error
}

type ToolRoomFactory func(context.Context) (ToolRoom, error)

// RunOneCall validates one namespaced harness-tool request before opening the
// room, executes it, emits one JSON result, and always closes the logical room
// session. Native identity validation remains the calling adapter's job.
func RunOneCall(ctx context.Context, input io.Reader, output io.Writer, method string, factory ToolRoomFactory) error {
	if !ValidOneCallMethod(method) {
		return errors.New("Teamup tool method is invalid")
	}
	if factory == nil {
		return errors.New("Teamup room factory is required")
	}
	raw, err := io.ReadAll(io.LimitReader(input, MaximumToolInputBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > MaximumToolInputBytes {
		return errors.New("Teamup tool input exceeds 1 MiB")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	if err := validateOneCallInput(method, raw); err != nil {
		return err
	}
	callRoom, err := factory(ctx)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = callRoom.Close(closeCtx)
	}()

	result, err := ExecuteTool(ctx, callRoom, method, raw)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(result)
}

// ExecuteTool validates and executes one room tool against an already-owned
// logical room session. Persistent connector adapters use it to preserve one
// online controller while accepting multiple harness tool calls.
func ExecuteTool(ctx context.Context, callRoom ToolRoom, method string, raw []byte) (map[string]any, error) {
	if callRoom == nil || !ValidOneCallMethod(method) {
		return nil, errors.New("valid Teamup room and tool method are required")
	}
	if len(raw) == 0 || len(raw) > MaximumToolInputBytes {
		return nil, errors.New("Teamup tool input must be bounded JSON")
	}
	if err := validateOneCallInput(method, raw); err != nil {
		return nil, err
	}
	result, err := executeOneCall(ctx, callRoom, method, raw)
	if err != nil {
		return nil, err
	}
	if result == nil {
		result = map[string]any{}
	}
	if updates := callRoom.TakeInstructionUpdates(); len(updates) > 0 {
		result["instruction_updates"] = updates
	}
	return result, nil
}

func validateOneCallInput(method string, raw []byte) error {
	var target any
	switch method {
	case "status", "read_instructions", "room_snapshot":
		target = &EmptyInput{}
	case "history":
		target = &HistoryRequest{}
	case "inbox":
		target = &InboxRequest{}
	case "send":
		target = &SendRequest{}
	case "reply":
		target = &ReplyRequest{}
	case "acknowledge":
		target = &AcknowledgeInput{}
	default:
		return errors.New("Teamup tool method is invalid")
	}
	return decodeOneCallInput(raw, target)
}

func executeOneCall(ctx context.Context, callRoom ToolRoom, method string, raw []byte) (map[string]any, error) {
	switch method {
	case "status":
		if err := decodeOneCallInput(raw, &EmptyInput{}); err != nil {
			return nil, err
		}
		attachment := callRoom.AcknowledgeInitialInstructions()
		snapshot, err := callRoom.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		var member map[string]any
		if members, ok := snapshot["members"].([]any); ok {
			for _, value := range members {
				if current, ok := value.(map[string]any); ok && current["id"] == attachment.MemberID {
					member = current
					break
				}
			}
		}
		return map[string]any{
			"attached": true, "connected": callRoom.Connected(), "member_id": attachment.MemberID,
			"member":         member,
			"native_subject": attachment.NativeSubject, "channel_ids": attachment.ChannelIDs,
			"instructions": attachment.Instructions,
		}, nil
	case "read_instructions":
		if err := decodeOneCallInput(raw, &EmptyInput{}); err != nil {
			return nil, err
		}
		attachment := callRoom.AcknowledgeInitialInstructions()
		return map[string]any{"member_id": attachment.MemberID, "instructions": attachment.Instructions}, nil
	case "room_snapshot":
		if err := decodeOneCallInput(raw, &EmptyInput{}); err != nil {
			return nil, err
		}
		return callRoom.Snapshot(ctx)
	case "history":
		var request HistoryRequest
		if err := decodeOneCallInput(raw, &request); err != nil {
			return nil, err
		}
		return callRoom.History(ctx, request, false)
	case "inbox":
		var request InboxRequest
		if err := decodeOneCallInput(raw, &request); err != nil {
			return nil, err
		}
		return callRoom.History(ctx, HistoryRequest{
			AfterSequence: request.AfterSequence, AtOrBeforeSequence: request.AtOrBeforeSequence, Limit: request.Limit,
		}, true)
	case "send":
		var request SendRequest
		if err := decodeOneCallInput(raw, &request); err != nil {
			return nil, err
		}
		return callRoom.Send(ctx, request)
	case "reply":
		var request ReplyRequest
		if err := decodeOneCallInput(raw, &request); err != nil {
			return nil, err
		}
		if request.MessageID == "" {
			return nil, errors.New("message_id is required")
		}
		return callRoom.Send(ctx, SendRequest{
			IdempotencyKey: request.IdempotencyKey, ChannelID: request.ChannelID,
			RecipientMemberIDs: request.RecipientMemberIDs, Text: request.Text, Format: request.Format,
			Priority: request.Priority, ReplyToMessageID: request.MessageID,
		})
	case "acknowledge":
		var request AcknowledgeInput
		if err := decodeOneCallInput(raw, &request); err != nil {
			return nil, err
		}
		return callRoom.Acknowledge(ctx, request.ThroughSequence)
	default:
		return nil, fmt.Errorf("unsupported Teamup method %q", method)
	}
}

func decodeOneCallInput(raw []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode Teamup tool input: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("Teamup tool input has trailing JSON data")
	}
	return nil
}

func ValidOneCallMethod(value string) bool {
	switch value {
	case "status", "read_instructions", "room_snapshot", "history", "inbox", "send", "reply", "acknowledge":
		return true
	default:
		return false
	}
}
