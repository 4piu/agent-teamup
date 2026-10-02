package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestControlProtocolStrictCommandShapes(t *testing.T) {
	valid := []string{
		`{"request_id":"r1","subject":"alpha","command":"attach","display_name":"Alpha"}`,
		`{"request_id":"r2","subject":"alpha","command":"publish_status","status":"idle","native_support":{"start":true,"queue":false,"steer":false,"interrupt":false}}`,
		`{"request_id":"r3","subject":"alpha","command":"pause","gate":"before_start"}`,
		`{"request_id":"r4","subject":"alpha","command":"release","gate":"before_start","delivery_id":"del_00000000000000000000000000"}`,
		`{"request_id":"r5","subject":"alpha","command":"set_native","available":false}`,
		`{"request_id":"r6","subject":"alpha","command":"ledger"}`,
		`{"request_id":"r7","subject":"alpha","command":"race_start","delivery_id":"del_00000000000000000000000000"}`,
		`{"request_id":"r8","subject":"alpha","command":"send_message","channel_id":"chn_00000000000000000000000000","recipient_member_id":"mem_00000000000000000000000000","text":"hello"}`,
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
		`{"request_id":"r1","request_id":"r2","subject":"alpha","command":"ledger"}`,
		`{"request_id":"r1","subject":"alpha","command":"unknown"}`,
		`{"request_id":"r1","subject":"alpha","command":"set_native"}`,
		`{"request_id":"r1","subject":"alpha","command":"set_native","available":null}`,
		`{"request_id":"r1","subject":"alpha","command":"set_native","active_turn":null}`,
		`{"request_id":"r1","subject":"alpha","command":"set_native","finish_mode":null}`,
		`{"request_id":"r1","subject":"alpha","command":"ledger"} {}`,
		`{"request_id":"r1","subject":"alpha","command":"race_start"}`,
		`{"request_id":"r1","subject":"alpha","command":"send_message","channel_id":"chn_00000000000000000000000000","recipient_member_id":"mem_00000000000000000000000000"}`,
		`{"request_id":"r1","subject":"alpha","command":"send_message","channel_id":null,"recipient_member_id":"mem_00000000000000000000000000","text":"hello"}`,
		`{"request_id":"r1","subject":"alpha","command":"send_message","channel_id":"chn_00000000000000000000000000","recipient_member_id":null,"text":"hello"}`,
		`{"request_id":"r1","subject":"alpha","command":"send_message","channel_id":"chn_00000000000000000000000000","recipient_member_id":"mem_00000000000000000000000000","text":null}`,
		`{"request_id":"r1","subject":"alpha","command":"send_message","channel_id":"chn_00000000000000000000000000","recipient_member_id":"mem_00000000000000000000000000","text":"hello","gate":"before_start"}`,
	}
	for _, input := range invalid {
		if _, err := decodeControlLine([]byte(input)); err == nil {
			t.Errorf("invalid command accepted: %s", input)
		}
	}
	oversizedText, _ := json.Marshal(map[string]any{"request_id": "r9", "subject": "alpha", "command": "send_message",
		"channel_id": "chn_00000000000000000000000000", "recipient_member_id": "mem_00000000000000000000000000",
		"text": strings.Repeat("x", 4097)})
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
	first := &fixtureSubject{name: "first", gates: make(map[string]*pausedGate), available: true, activeTurn: true, finishMode: "normal"}
	second := &fixtureSubject{name: "second", gates: make(map[string]*pausedGate), available: true, activeTurn: true, finishMode: "normal"}
	if err := first.pause("pause-first", "before_start", "delivery-a"); err != nil {
		t.Fatal(err)
	}
	if len(second.gates) != 0 {
		t.Fatal("first subject gate leaked to second subject")
	}
	value := false
	if _, err := first.setNative(&value, &value, "invalid-mode"); err == nil {
		t.Fatal("invalid finish mode was accepted")
	}
	if !first.available || !first.activeTurn || first.finishMode != "normal" {
		t.Fatalf("rejected native update partially mutated state: available=%t active=%t mode=%q",
			first.available, first.activeTurn, first.finishMode)
	}
	if !second.available || !second.activeTurn || second.finishMode != "normal" {
		t.Fatal("first subject native update leaked to second subject")
	}
}
