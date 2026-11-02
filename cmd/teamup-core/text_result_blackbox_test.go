package main

import (
	"encoding/json"
	"strings"
	"testing"
)

const (
	blackboxInstructionUpdatesHeading = "\n\n# Channel instruction updates\n"
	blackboxMoreInstructionsPending   = "\n\nMore channel instruction changes are pending; call read_instructions."
	blackboxRoomInstructionsHeading   = "\n\n# Room instructions\n"
	blackboxRoomInstructionsPending   = "\n\nA room policy update is pending; call read_instructions with {\"room\":true} to read its whole body."
)

// parseBlackboxToolText splits a model-facing tool result text into its
// receipt object and any channel instruction updates. The receipt is one
// compact JSON line, optionally preceded by an "[oversized result: ...]"
// line; the updates section and the pending notice are optional.
func parseBlackboxToolText(t *testing.T, text string) (map[string]any, []map[string]any) {
	t.Helper()
	body := strings.ReplaceAll(strings.TrimSuffix(text, blackboxMoreInstructionsPending), blackboxRoomInstructionsPending, "")
	// Current connector status may append its diagnostic section. Keep later
	// instruction sections intact so their existing whole-record checks still run.
	if before, after, present := strings.Cut(body, "\n\nRecent problems:\n"); present {
		end := len(after)
		for _, heading := range []string{blackboxInstructionUpdatesHeading, blackboxRoomInstructionsHeading} {
			if at := strings.Index(after, heading); at >= 0 && at < end {
				end = at
			}
		}
		if strings.TrimSpace(after[:end]) == "" {
			t.Fatalf("empty recent problems section: %q", text)
		}
		body = before + after[end:]
	}
	receiptText, updatesText, hasUpdates := strings.Cut(body, blackboxInstructionUpdatesHeading)
	if first, policyText, present := strings.Cut(receiptText, blackboxRoomInstructionsHeading); present {
		var policy struct {
			RoomInstructions map[string]any `json:"room_instructions"`
		}
		if err := json.Unmarshal([]byte(policyText), &policy); err != nil || policy.RoomInstructions == nil || len(policy.RoomInstructions) != 6 {
			t.Fatalf("room policy is not one whole six-field record: %v; text=%q", err, policyText)
		}
		receiptText = first
	}
	if strings.HasPrefix(receiptText, "[oversized result:") {
		_, receiptText, _ = strings.Cut(receiptText, "\n")
	}
	if strings.Contains(receiptText, "\n") {
		t.Fatalf("receipt is not one JSON line: %q", text)
	}
	var receipt map[string]any
	if err := json.Unmarshal([]byte(receiptText), &receipt); err != nil {
		t.Fatalf("receipt is not a JSON object: %v; text=%q", err, text)
	}
	var updates []map[string]any
	if hasUpdates {
		if err := json.Unmarshal([]byte(updatesText), &updates); err != nil {
			t.Fatalf("instruction updates are not a JSON array: %v; text=%q", err, text)
		}
	}
	return receipt, updates
}

// parseBlackboxToolString unquotes a JSON string result (shared hold
// tool_response.result, Copilot bridge payload) and parses its text.
func parseBlackboxToolString(t *testing.T, raw []byte) (map[string]any, []map[string]any) {
	t.Helper()
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		t.Fatalf("result is not a JSON string: %v; raw=%s", err, raw)
	}
	return parseBlackboxToolText(t, text)
}

// blackboxReceiptJSON re-encodes the receipt of an MCP text tool result for
// substring assertions.
func blackboxReceiptJSON(t *testing.T, text string) string {
	t.Helper()
	receipt, _ := parseBlackboxToolText(t, text)
	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
