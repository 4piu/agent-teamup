package plugins

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// C-3: the session manager's worker.conversation result schema admits a turn with omitted_items, validated by the core's
// own schema compiler and validator (the same calls that admit a service command's succeeded report), and refuses a
// negative count and an unknown field.
func TestSessionManagerConversationSchemaAdmitsOmittedItems(t *testing.T) {
	data, err := os.ReadFile("../../plugins/session-manager/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Operations []struct {
			ID           string          `json:"id"`
			ResultSchema json.RawMessage `json:"result_schema"`
		} `json:"operations"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	var schema json.RawMessage
	for _, operation := range manifest.Operations {
		if operation.ID == "worker.conversation" {
			schema = operation.ResultSchema
		}
	}
	if schema == nil {
		t.Fatal("the manifest has no worker.conversation operation")
	}
	_, validator, err := compileSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	result := func(turnFields string) any {
		document := `{"binding_id":"bnd_0123456789abcdef0123456789abcdef","entries":[{"source":"native_only","trigger":"self","at":"2026-10-21T00:00:00Z","turns":[],
"native":{"key":"k","inputs":[],"items":[{"id":"i","kind":"tool"}],"running":false` + turnFields + `}}],"history":{"available":true},"next_cursor":null}`
		decoder := json.NewDecoder(bytes.NewReader([]byte(document)))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if err := validator.Validate(result("")); err != nil {
		t.Fatalf("a turn without omitted_items: %v", err)
	}
	if err := validator.Validate(result(`,"omitted_items":7`)); err != nil {
		t.Fatalf("a turn with omitted_items: %v", err)
	}
	if err := validator.Validate(result(`,"omitted_items":-1`)); err == nil {
		t.Fatal("a negative omitted_items was admitted")
	}
	if err := validator.Validate(result(`,"omitted_count":7`)); err == nil {
		t.Fatal("an undeclared field was admitted")
	}
}
