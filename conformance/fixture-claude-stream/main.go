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
	initialized := false
	for scanner.Scan() {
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
		emit(encoder, map[string]any{"type": "command_lifecycle", "command_uuid": frame.UUID, "session_id": eventSession, "state": "queued"})
		emit(encoder, map[string]any{"type": "command_lifecycle", "command_uuid": frame.UUID, "session_id": eventSession, "state": "started"})
		if !initialized && *scenario != "no-init" {
			version := fixtureVersion
			if *scenario == "wrong-version" {
				version = "2.1.999"
			}
			emit(encoder, map[string]any{
				"type": "system", "subtype": "init", "session_id": eventSession,
				"claude_code_version": version,
				"capabilities":        []string{"interrupt_receipt_v1", "interrupt_cancel_queued_v1", "msg_lifecycle_v1"},
			})
			initialized = true
		}
		emit(encoder, map[string]any{"type": "user", "uuid": frame.UUID, "session_id": eventSession, "message": frame.Message})
		emit(encoder, map[string]any{"type": "assistant", "session_id": eventSession, "message": map[string]any{"role": "assistant", "content": "fixture"}})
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
		emit(encoder, map[string]any{"type": "command_lifecycle", "command_uuid": frame.UUID, "session_id": eventSession, "state": terminal})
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
