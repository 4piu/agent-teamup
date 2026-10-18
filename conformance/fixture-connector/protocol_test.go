package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestControlProtocolStrictCommandShapes(t *testing.T) {
	const (
		chn = "chn_00000000000000000000000000"
		mem = "mem_00000000000000000000000000"
		msg = "msg_00000000000000000000000000"
		ntc = "ntc_00000000000000000000000000"
	)
	valid := []string{
		`{"request_id":"r1","subject":"alpha","command":"attach","display_name":"Alpha"}`,
		`{"request_id":"r2","subject":"alpha","command":"publish_status","status":"idle","native_support":{"start":true,"queue":false,"steer":false,"interrupt":false}}`,
		`{"request_id":"r2b","subject":"alpha","command":"publish_status","status":"busy","native_support":{"start":true,"queue":true,"steer":true,"interrupt":false},"wake_mode":"queued_only","reason":null}`,
		`{"request_id":"r3","subject":"alpha","command":"pause","gate":"before_wake_effect"}`,
		`{"request_id":"r4","subject":"alpha","command":"release","gate":"after_wake_effect"}`,
		`{"request_id":"r5","subject":"alpha","command":"set_native","available":false}`,
		`{"request_id":"r5b","subject":"alpha","command":"set_native","wake_mode":"pull_only"}`,
		`{"request_id":"r6","subject":"alpha","command":"ledger"}`,
		`{"request_id":"r8","subject":"alpha","command":"send_message","channel_id":"` + chn + `","recipient_member_id":"` + mem + `","text":"hello"}`,
		`{"request_id":"r8b","subject":"alpha","command":"send_message","channel_id":"` + chn + `","recipient_member_id":"` + mem + `","text":"hello","priority":"urgent","reply_to_message_id":"` + msg + `","idempotency_key":"k-1","lose_response":true}`,
		`{"request_id":"r8c","subject":"alpha","command":"send_message","channel_id":"` + chn + `","recipient_member_id":"` + mem + `","text":"hello","priority":"priority"}`,
		`{"request_id":"r9","subject":"alpha","command":"read_inbox"}`,
		`{"request_id":"r9b","subject":"alpha","command":"read_inbox","after_sequence":0,"channel_id":"` + chn + `","limit":2}`,
		`{"request_id":"r10","subject":"alpha","command":"read_summary"}`,
		`{"request_id":"r11","subject":"alpha","command":"read_message","id":"` + msg + `"}`,
		`{"request_id":"r11b","subject":"alpha","command":"read_message","id":"` + ntc + `"}`,
		`{"request_id":"r12","subject":"alpha","command":"acknowledge","ids":["` + msg + `","` + ntc + `"]}`,
		`{"request_id":"r12b","subject":"alpha","command":"acknowledge","ids":["` + msg + `"],"lose_response":true}`,
	}
	for _, input := range valid {
		if _, err := decodeControlLine([]byte(input)); err != nil {
			t.Errorf("valid command %s: %v", input, err)
		}
	}
	invalid := []string{
		`{"request_id":"r1","subject":"alpha","command":"attach","display_name":"Alpha","methods":[]}`,
		`{"request_id":"r1","subject":"alpha","command":"attach","display_name":null}`,
		`{"request_id":"r1","subject":"alpha","command":"publish_status","native_support":null}`,
		`{"request_id":"r1","subject":"alpha","command":"publish_status","status":"idle","native_support":{"start":true}}`,
		`{"request_id":"r1","subject":"alpha","command":"publish_status","methods":[]}`,
		`{"request_id":"r1","subject":"alpha","command":"publish_status","status":"idle","native_support":{"start":true,"queue":false,"steer":false,"interrupt":false},"wake_mode":"push"}`,
		`{"request_id":"r1","subject":"alpha","command":"publish_status","status":"idle","native_support":{"start":true,"queue":false,"steer":false,"interrupt":false},"wake_mode":null}`,
		`{"request_id":"r1","request_id":"r2","subject":"alpha","command":"ledger"}`,
		`{"request_id":"r1","subject":"alpha","command":"unknown"}`,
		`{"request_id":"r1","subject":"alpha","command":"set_native"}`,
		`{"request_id":"r1","subject":"alpha","command":"set_native","available":null}`,
		`{"request_id":"r1","subject":"alpha","command":"set_native","active_turn":null}`,
		`{"request_id":"r1","subject":"alpha","command":"set_native","wake_mode":"steer"}`,
		`{"request_id":"r1","subject":"alpha","command":"ledger"} {}`,
		`{"request_id":"r1","subject":"alpha","command":"pause"}`,
		`{"request_id":"r1","subject":"alpha","command":"pause","gate":"before_wake_effect","delivery_id":"del_00000000000000000000000000"}`,
		// Retired delivery-era commands and fields.
		`{"request_id":"r1","subject":"alpha","command":"race_start","delivery_id":"del_00000000000000000000000000"}`,
		`{"request_id":"r1","subject":"alpha","command":"replay_finish","input_id":"inp_00000000000000000000000000"}`,
		`{"request_id":"r1","subject":"alpha","command":"ledger_messages","input_id":"inp_00000000000000000000000000"}`,
		`{"request_id":"r1","subject":"alpha","command":"set_native","finish_mode":"normal"}`,
		`{"request_id":"r1","subject":"alpha","command":"set_native","start_mode":"normal"}`,
		`{"request_id":"r1","subject":"alpha","command":"send_message","channel_id":"` + chn + `","recipient_member_id":"` + mem + `"}`,
		`{"request_id":"r1","subject":"alpha","command":"send_message","channel_id":null,"recipient_member_id":"` + mem + `","text":"hello"}`,
		`{"request_id":"r1","subject":"alpha","command":"send_message","channel_id":"` + chn + `","recipient_member_id":null,"text":"hello"}`,
		`{"request_id":"r1","subject":"alpha","command":"send_message","channel_id":"` + chn + `","recipient_member_id":"` + mem + `","text":null}`,
		`{"request_id":"r1","subject":"alpha","command":"send_message","channel_id":"` + chn + `","recipient_member_id":"` + mem + `","text":"hello","gate":"before_wake_effect"}`,
		`{"request_id":"r1","subject":"alpha","command":"send_message","channel_id":"` + chn + `","recipient_member_id":"` + mem + `","text":"hello","reply_to_message_id":"` + ntc + `"}`,
		`{"request_id":"r1","subject":"alpha","command":"send_message","channel_id":"` + chn + `","recipient_member_id":"` + mem + `","text":"hello","lose_response":null}`,
		`{"request_id":"r1","subject":"alpha","command":"read_inbox","after_sequence":-1}`,
		`{"request_id":"r1","subject":"alpha","command":"read_inbox","limit":0}`,
		`{"request_id":"r1","subject":"alpha","command":"read_inbox","channel_id":"` + mem + `"}`,
		`{"request_id":"r1","subject":"alpha","command":"read_inbox","after_sequence":null}`,
		`{"request_id":"r1","subject":"alpha","command":"read_summary","id":"` + msg + `"}`,
		`{"request_id":"r1","subject":"alpha","command":"read_message"}`,
		`{"request_id":"r1","subject":"alpha","command":"read_message","id":"` + mem + `"}`,
		`{"request_id":"r1","subject":"alpha","command":"acknowledge"}`,
		`{"request_id":"r1","subject":"alpha","command":"acknowledge","ids":[]}`,
		`{"request_id":"r1","subject":"alpha","command":"acknowledge","ids":null}`,
		`{"request_id":"r1","subject":"alpha","command":"acknowledge","ids":["` + chn + `"]}`,
		`{"request_id":"r1","subject":"alpha","command":"acknowledge","after_sequence":5}`,
	}
	for _, input := range invalid {
		if _, err := decodeControlLine([]byte(input)); err == nil {
			t.Errorf("invalid command accepted: %s", input)
		}
	}
	oversizedText, _ := json.Marshal(map[string]any{"request_id": "r9", "subject": "alpha", "command": "send_message",
		"channel_id": chn, "recipient_member_id": mem, "text": strings.Repeat("x", 4097)})
	tooMany := make([]string, maxAcknowledgeIDs+1)
	for index := range tooMany {
		tooMany[index] = msg
	}
	oversizedAck, _ := json.Marshal(map[string]any{"request_id": "r10", "subject": "alpha", "command": "acknowledge", "ids": tooMany})
	if _, err := decodeControlLine(oversizedAck); err == nil {
		t.Fatal("acknowledge accepted more IDs than one request may carry")
	}
	if _, err := decodeControlLine(oversizedText); err == nil {
		t.Fatal("oversized send_message text was accepted")
	}
}

func TestControlProtocolLineLimitExcludesNewline(t *testing.T) {
	prefix := `{"request_id":"r1","subject":"alpha","command":"ledger"}`
	exact := prefix + strings.Repeat(" ", maxControlLineBytes-len(prefix))
	if len(exact) != maxControlLineBytes {
		t.Fatal("bad exact-boundary fixture")
	}
	var commands []controlCommand
	if err := readControlLines(strings.NewReader(exact+"\n"), func(command controlCommand) error {
		commands = append(commands, command)
		return nil
	}); err != nil || len(commands) != 1 {
		t.Fatalf("exact 64 KiB payload: commands=%d err=%v", len(commands), err)
	}
	over := exact + " "
	if err := readControlLines(strings.NewReader(over+"\n"), func(controlCommand) error { return nil }); err == nil {
		t.Fatal("over-limit payload was accepted")
	}
	if _, err := decodeControlLine([]byte(over)); err == nil {
		t.Fatal("direct over-limit payload was accepted")
	}
}

func TestControlWriterLineLimitAndEnvelope(t *testing.T) {
	var output bytes.Buffer
	writer := controlWriter{writer: &output}
	ok := true
	if err := writer.write(controlEnvelope{Type: "response", RequestID: "r1", Subject: "alpha", OK: &ok,
		Result: json.RawMessage(`{"member_id":"mem_00000000000000000000000000"}`)}); err != nil {
		t.Fatal(err)
	}
	if output.Bytes()[output.Len()-1] != '\n' || output.Len()-1 > maxControlLineBytes {
		t.Fatalf("invalid bounded NDJSON output length %d", output.Len())
	}
	huge := controlEnvelope{Type: "response", RequestID: "r1", Subject: "alpha", OK: &ok,
		Result: json.RawMessage(`{"value":"` + strings.Repeat("x", maxControlLineBytes) + `"}`)}
	if err := writer.write(huge); err == nil {
		t.Fatal("oversized response was accepted")
	}
}

func TestSubjectControlStateIsIsolatedAndSetNativeIsAtomic(t *testing.T) {
	first := &fixtureSubject{name: "first", gates: make(map[string]*pausedGate), available: true, activeTurn: true}
	second := &fixtureSubject{name: "second", gates: make(map[string]*pausedGate), available: true, activeTurn: true}
	if err := first.pause("pause-first", "before_wake_effect"); err != nil {
		t.Fatal(err)
	}
	if err := first.pause("pause-again", "before_wake_effect"); err == nil {
		t.Fatal("a gate was paused twice")
	}
	if err := first.pause("pause-retired", "before_start"); err == nil {
		t.Fatal("a retired delivery gate was accepted")
	}
	if len(second.gates) != 0 {
		t.Fatal("first subject gate leaked to second subject")
	}
	value := false
	if _, err := first.setNative(&value, &value, "invalid-mode"); err == nil {
		t.Fatal("invalid wake mode was accepted")
	}
	if !first.available || !first.activeTurn || first.wakeMode != "" {
		t.Fatalf("rejected native update partially mutated state: available=%t active=%t mode=%q",
			first.available, first.activeTurn, first.wakeMode)
	}
	if _, err := first.setNative(nil, nil, "pull_only"); err != nil || first.wakeMode != "pull_only" {
		t.Fatalf("wake mode update: %v mode=%q", err, first.wakeMode)
	}
	if !second.available || !second.activeTurn || second.wakeMode != "" {
		t.Fatal("first subject native update leaked to second subject")
	}
}
