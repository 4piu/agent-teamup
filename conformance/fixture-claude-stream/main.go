package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
)

const (
	fixtureVersion = "2.1.278"
	defaultSession = "00000000-0000-4000-8000-000000000001"
)

type userFrame struct {
	Type      string `json:"type"`
	UUID      string `json:"uuid"`
	SessionID string `json:"session_id"`
	Message   struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"message"`
}

type controlFrame struct {
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
	Request   struct {
		Subtype string `json:"subtype"`
	} `json:"request"`
}

func main() {
	scenario := flag.String("scenario", "happy", "fixture scenario")
	session := flag.String("session", defaultSession, "native session UUID")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	scanner := bufio.NewScanner(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	active := ""
	selfStarted := false
	for scanner.Scan() {
		var header struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(scanner.Bytes(), &header) != nil {
			fmt.Fprintln(os.Stderr, "invalid frame")
			os.Exit(1)
		}
		if header.Type == "control_request" {
			var control controlFrame
			if json.Unmarshal(scanner.Bytes(), &control) != nil || control.RequestID == "" || control.Request.Subtype != "interrupt" || active == "" {
				fmt.Fprintln(os.Stderr, "invalid control frame")
				os.Exit(1)
			}
			subtype := "success"
			response := map[string]any{"type": "control_response", "response": map[string]any{"subtype": subtype, "request_id": control.RequestID, "response": map[string]any{}}}
			if *scenario == "interrupt-error" {
				response = map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": control.RequestID, "error": "fixture refusal"}}
			}
			emit(encoder, response)
			if *scenario != "interrupt-error" {
				emit(encoder, map[string]any{"type": "result", "subtype": "error_during_execution", "terminal_reason": "aborted_streaming", "is_error": true, "session_id": *session, "result": "", "user_message_uuid": active})
				emit(encoder, map[string]any{"type": "command_lifecycle", "command_uuid": active, "session_id": *session, "state": "cancelled"})
				active = ""
			}
			continue
		}
		var frame userFrame
		if json.Unmarshal(scanner.Bytes(), &frame) != nil || frame.Type != "user" || frame.UUID == "" || frame.Message.Role != "user" || frame.Message.Content == "" {
			fmt.Fprintln(os.Stderr, "invalid user frame")
			os.Exit(1)
		}
		if *scenario == "exit-before-queued" {
			return
		}
		if *scenario == "malformed" {
			fmt.Println("{")
			return
		}
		eventSession := *session
		if *scenario == "wrong-session" {
			eventSession = "00000000-0000-4000-8000-000000000099"
		}
		if *scenario == "active-queue" {
			if active == "" {
				emit(encoder, map[string]any{"type": "command_lifecycle", "command_uuid": frame.UUID, "session_id": eventSession, "state": "queued"})
				emit(encoder, map[string]any{"type": "command_lifecycle", "command_uuid": frame.UUID, "session_id": eventSession, "state": "started"})
				emit(encoder, map[string]any{"type": "system", "subtype": "init", "session_id": eventSession, "claude_code_version": fixtureVersion, "capabilities": []string{"interrupt_receipt_v1", "interrupt_cancel_queued_v1", "msg_lifecycle_v1"}})
				emit(encoder, map[string]any{"type": "user", "uuid": frame.UUID, "session_id": eventSession, "message": frame.Message})
				active = frame.UUID
				continue
			}
			emit(encoder, map[string]any{"type": "command_lifecycle", "command_uuid": frame.UUID, "session_id": eventSession, "state": "queued"})
			emit(encoder, map[string]any{"type": "result", "subtype": "success", "terminal_reason": "completed", "is_error": false, "session_id": eventSession, "result": "first result", "user_message_uuid": active})
			emit(encoder, map[string]any{"type": "command_lifecycle", "command_uuid": active, "session_id": eventSession, "state": "completed"})
			emit(encoder, map[string]any{"type": "command_lifecycle", "command_uuid": frame.UUID, "session_id": eventSession, "state": "started"})
			emit(encoder, map[string]any{"type": "system", "subtype": "init", "session_id": eventSession, "claude_code_version": fixtureVersion, "capabilities": []string{"interrupt_receipt_v1", "interrupt_cancel_queued_v1", "msg_lifecycle_v1"}})
			emit(encoder, map[string]any{"type": "user", "uuid": frame.UUID, "session_id": eventSession, "message": frame.Message})
			emit(encoder, map[string]any{"type": "result", "subtype": "success", "terminal_reason": "completed", "is_error": false, "session_id": eventSession, "result": "second result", "user_message_uuid": frame.UUID})
			emit(encoder, map[string]any{"type": "command_lifecycle", "command_uuid": frame.UUID, "session_id": eventSession, "state": "completed"})
			active = ""
			continue
		}
		emit(encoder, map[string]any{"type": "command_lifecycle", "command_uuid": frame.UUID, "session_id": eventSession, "state": "queued"})
		emit(encoder, map[string]any{"type": "command_lifecycle", "command_uuid": frame.UUID, "session_id": eventSession, "state": "started"})
		if *scenario != "no-init" {
			version := fixtureVersion
			if *scenario == "wrong-version" {
				version = "2.1.999"
			}
			emit(encoder, map[string]any{
				"type": "system", "subtype": "init", "session_id": eventSession,
				"claude_code_version": version,
				"capabilities":        []string{"interrupt_receipt_v1", "interrupt_cancel_queued_v1", "msg_lifecycle_v1"},
			})
		}
		if *scenario == "exit-after-receipt" {
			return
		}
		emit(encoder, map[string]any{"type": "user", "uuid": frame.UUID, "session_id": eventSession, "message": frame.Message})
		emit(encoder, map[string]any{"type": "assistant", "session_id": eventSession, "message": map[string]any{"role": "assistant", "content": "fixture"}})
		if *scenario == "interrupt" || *scenario == "interrupt-error" {
			active = frame.UUID
			continue
		}
		terminal := "completed"
		isError := false
		subtype := "success"
		if *scenario == "failed" {
			terminal, isError, subtype = "failed", true, "error"
		}
		emit(encoder, map[string]any{
			"type": "result", "subtype": subtype, "terminal_reason": terminal,
			"is_error": isError, "session_id": eventSession,
			"result": "fixture result", "user_message_uuid": frame.UUID,
		})
		if *scenario == "exit-after-result" {
			return
		}
		emit(encoder, map[string]any{"type": "command_lifecycle", "command_uuid": frame.UUID, "session_id": eventSession, "state": terminal})
		if *scenario == "self-started-turn" && !selfStarted {
			// Claude Code 2.1.x starts a turn of its own when a background
			// task finishes: no input, no lifecycle frames, and a result that
			// carries no user_message_uuid (observed against a fake API).
			selfStarted = true
			emit(encoder, map[string]any{"type": "system", "subtype": "task_notification", "task_id": "bfixture1", "status": "completed", "session_id": eventSession})
			emit(encoder, map[string]any{"type": "system", "subtype": "init", "session_id": eventSession, "claude_code_version": fixtureVersion, "capabilities": []string{"interrupt_receipt_v1", "interrupt_cancel_queued_v1", "msg_lifecycle_v1"}})
			emit(encoder, map[string]any{"type": "assistant", "session_id": eventSession, "message": map[string]any{"role": "assistant", "content": "fixture background notice"}})
			emit(encoder, map[string]any{"type": "result", "subtype": "success", "terminal_reason": "completed", "is_error": false, "session_id": eventSession, "result": "fixture background notice"})
		}
	}
	if err := scanner.Err(); err != nil {
		os.Exit(1)
	}
}

func emit(encoder *json.Encoder, value any) {
	if encoder.Encode(value) != nil {
		os.Exit(1)
	}
}
