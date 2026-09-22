package copilot

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// RunManagedHold keeps the exact managed Copilot member present and executes
// bounded tool calls over one private stdio stream. It exposes no native
// delivery method.
func RunManagedHold(ctx context.Context, input io.Reader, output io.Writer, sessionID string) error {
	canonical, err := canonicalSessionID(sessionID)
	if err != nil || canonical != sessionID {
		return errors.New("Copilot ACP session ID is invalid")
	}
	room, err := localroom.New(ctx, localroom.Options{
		Profile: connectorchat.Profile{
			AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
			DisplayPrefix: "Copilot", Description: "GitHub Copilot CLI managed ACP conversation",
		},
		Subject: sessionID, Methods: []localroom.MethodAdvertisement{},
		AvailabilityState: "available", WorkState: "unknown",
	})
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = room.Close(closeCtx)
	}()
	attachment := room.AcknowledgeInitialInstructions()
	if attachment.MemberID == "" || attachment.NativeSubject != sessionID {
		return errors.New("Copilot managed presence attached to the wrong member")
	}
	if err = json.NewEncoder(output).Encode(map[string]string{"member_id": attachment.MemberID, "native_subject": attachment.NativeSubject}); err != nil {
		return err
	}
	type request struct {
		ID     uint64          `json:"id"`
		Method string          `json:"method"`
		Input  json.RawMessage `json:"input"`
	}
	type response struct {
		ID     uint64         `json:"id"`
		Result map[string]any `json:"result,omitempty"`
		Error  string         `json:"error,omitempty"`
	}
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 32<<10), connectorchat.MaximumToolInputBytes+(64<<10))
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	for scanner.Scan() {
		var call request
		if json.Unmarshal(scanner.Bytes(), &call) != nil || call.ID == 0 || !connectorchat.ValidOneCallMethod(call.Method) || len(call.Input) == 0 {
			return errors.New("invalid managed Copilot tool request")
		}
		result, callErr := connectorchat.ExecuteTool(ctx, room, call.Method, call.Input)
		reply := response{ID: call.ID, Result: result}
		if callErr != nil {
			reply.Result = nil
			reply.Error = strings.TrimSpace(callErr.Error())
			if reply.Error == "" || len(reply.Error) > 512 {
				reply.Error = "Teamup connector tool failed"
			}
		}
		if err = encoder.Encode(reply); err != nil {
			return err
		}
	}
	if err = scanner.Err(); err != nil {
		return err
	}
	return io.EOF
}
