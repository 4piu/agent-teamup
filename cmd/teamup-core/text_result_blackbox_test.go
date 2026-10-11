package main

import (
	"encoding/json"
	"strings"
	"testing"
)

const (
	blackboxInstructionUpdatesHeading = "\n\n# Channel instruction updates\n"
	blackboxMoreInstructionsPending   = "\n\nMore channel instruction changes are pending; call read_instructions."
)

// parseBlackboxToolText splits a model-facing tool result text into its
// receipt object and any channel instruction updates. The receipt is one
// compact JSON line, optionally preceded by an "[oversized result: ...]"
// line; the updates section and the pending notice are optional.
func parseBlackboxToolText(t *testing.T, text string) (map[string]any, []map[string]any) {
	t.Helper()
	body := strings.TrimSuffix(text, blackboxMoreInstructionsPending)
	receiptText, updatesText, hasUpdates := strings.Cut(body, blackboxInstructionUpdatesHeading)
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
