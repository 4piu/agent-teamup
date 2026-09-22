package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const maximumToolInputBytes = 1 << 20

var sessionIDPattern = regexp.MustCompile(`^ses_[A-Za-z0-9]{16,128}$`)

type room interface {
	Attachment() connectorchat.Attachment
	AcknowledgeInitialInstructions() connectorchat.Attachment
	Connected() bool
	Snapshot(context.Context) (map[string]any, error)
	History(context.Context, connectorchat.HistoryRequest, bool) (map[string]any, error)
	Send(context.Context, connectorchat.SendRequest) (map[string]any, error)
	Acknowledge(context.Context, int64) (map[string]any, error)
	TakeInstructionUpdates() []connectorchat.Instruction
	Close(context.Context) error
}

type roomFactory func(context.Context, string) (room, error)

func newLocalRoom(parent context.Context, subject string) (room, error) {
	return localroom.New(parent, localroom.Options{
		Profile: connectorchat.Profile{
			AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
			DisplayPrefix: "OpenCode", Description: "OpenCode project-plugin conversation",
		},
		Subject: subject, Methods: []localroom.MethodAdvertisement{},
		AvailabilityState: "available", WorkState: "unknown",
	})
}

// RunTool performs one bounded room operation for the exact session ID supplied
// by OpenCode's tool executor context. The room session intentionally closes
// after the call, so this first profile is truthful pull-on-call participation.
func RunTool(ctx context.Context, input io.Reader, output io.Writer, sessionID, method string) error {
	return runTool(ctx, input, output, sessionID, method, newLocalRoom)
}

func runTool(ctx context.Context, input io.Reader, output io.Writer, sessionID, method string, factory roomFactory) error {
	if !sessionIDPattern.MatchString(sessionID) {
		return errors.New("OpenCode session ID is invalid")
	}
	if !validToolMethod(method) {
		return errors.New("OpenCode Teamup tool method is invalid")
	}
	if factory == nil {
		return errors.New("OpenCode room factory is required")
	}
	raw, err := io.ReadAll(io.LimitReader(input, maximumToolInputBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maximumToolInputBytes {
		return errors.New("OpenCode Teamup tool input exceeds 1 MiB")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	if err := validateToolInput(method, raw); err != nil {
		return err
	}
	callRoom, err := factory(ctx, sessionID)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = callRoom.Close(closeCtx)
	}()

	result, err := executeTool(ctx, callRoom, method, raw)
	if err != nil {
		return err
	}
	if result == nil {
		result = map[string]any{}
	}
	if updates := callRoom.TakeInstructionUpdates(); len(updates) > 0 {
		result["instruction_updates"] = updates
	}
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(result)
}

func validateToolInput(method string, raw []byte) error {
	var target any
	switch method {
	case "status", "read_instructions", "room_snapshot":
		target = &connectorchat.EmptyInput{}
	case "history":
		target = &connectorchat.HistoryRequest{}
	case "inbox":
		target = &connectorchat.InboxRequest{}
	case "send":
		target = &connectorchat.SendRequest{}
	case "reply":
		target = &connectorchat.ReplyRequest{}
	case "acknowledge":
		target = &connectorchat.AcknowledgeInput{}
	default:
		return errors.New("OpenCode Teamup tool method is invalid")
	}
	return decodeInput(raw, target)
}

func executeTool(ctx context.Context, callRoom room, method string, raw []byte) (map[string]any, error) {
	switch method {
	case "status":
		if err := decodeInput(raw, &connectorchat.EmptyInput{}); err != nil {
			return nil, err
		}
		attachment := callRoom.AcknowledgeInitialInstructions()
		return map[string]any{
			"attached": true, "connected": callRoom.Connected(), "member_id": attachment.MemberID,
			"native_subject": attachment.NativeSubject, "channel_ids": attachment.ChannelIDs,
			"instructions": attachment.Instructions, "delivery_methods": []any{},
		}, nil
	case "read_instructions":
		if err := decodeInput(raw, &connectorchat.EmptyInput{}); err != nil {
			return nil, err
		}
		attachment := callRoom.AcknowledgeInitialInstructions()
		return map[string]any{"member_id": attachment.MemberID, "instructions": attachment.Instructions}, nil
	case "room_snapshot":
		if err := decodeInput(raw, &connectorchat.EmptyInput{}); err != nil {
			return nil, err
		}
		return callRoom.Snapshot(ctx)
	case "history":
		var request connectorchat.HistoryRequest
		if err := decodeInput(raw, &request); err != nil {
			return nil, err
		}
		return callRoom.History(ctx, request, false)
	case "inbox":
		var request connectorchat.InboxRequest
		if err := decodeInput(raw, &request); err != nil {
			return nil, err
		}
		return callRoom.History(ctx, connectorchat.HistoryRequest{
			AfterSequence: request.AfterSequence, AtOrBeforeSequence: request.AtOrBeforeSequence, Limit: request.Limit,
		}, true)
	case "send":
		var request connectorchat.SendRequest
		if err := decodeInput(raw, &request); err != nil {
			return nil, err
		}
		return callRoom.Send(ctx, request)
	case "reply":
		var request connectorchat.ReplyRequest
		if err := decodeInput(raw, &request); err != nil {
			return nil, err
		}
		if request.MessageID == "" {
			return nil, errors.New("message_id is required")
		}
		return callRoom.Send(ctx, connectorchat.SendRequest{
			IdempotencyKey: request.IdempotencyKey, ChannelID: request.ChannelID,
			RecipientMemberIDs: request.RecipientMemberIDs, Text: request.Text, Format: request.Format,
			Importance: request.Importance, ReplyToMessageID: request.MessageID,
			CorrelationID: request.CorrelationID, AllowOfflineAgent: request.AllowOfflineAgent, Delivery: request.Delivery,
		})
	case "acknowledge":
		var request connectorchat.AcknowledgeInput
		if err := decodeInput(raw, &request); err != nil {
			return nil, err
		}
		return callRoom.Acknowledge(ctx, request.ThroughSequence)
	default:
		return nil, fmt.Errorf("unsupported OpenCode Teamup method %q", method)
	}
}

func decodeInput(raw []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode OpenCode Teamup tool input: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("OpenCode Teamup tool input has trailing JSON data")
	}
	return nil
}

func validToolMethod(value string) bool {
	switch value {
	case "status", "read_instructions", "room_snapshot", "history", "inbox", "send", "reply", "acknowledge":
		return true
	default:
		return false
	}
}
