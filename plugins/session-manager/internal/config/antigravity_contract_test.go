package config

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func compiledSchema(t *testing.T, name string) *jsonschema.Schema {
	t.Helper()
	data, err := os.ReadFile("../../schemas/" + name + ".schema.json")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	id := "urn:teamup:antigravity:" + name
	if err := c.AddResource(id, doc); err != nil {
		t.Fatal(err)
	}
	schema, err := c.Compile(id)
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

// AG-20: antigravity-acp takes danger-full-access and no base_instructions,
// in the host's checks and in the room's template schema.
func TestAntigravityTemplateRules(t *testing.T) {
	profile := func(sandbox, instructions string) Document {
		return Document{Profiles: map[string]Profile{"agy": {Adapter: AntigravityAdapterID, Sandbox: sandbox, ApprovalPolicy: "never", BaseInstructions: instructions}}}
	}
	if err := profile("danger-full-access", "").Validate(); err != nil {
		t.Fatal(err)
	}
	if err := profile("workspace-write", "").Validate(); err == nil || err.Error() != "Antigravity requires danger-full-access" {
		t.Fatalf("sandbox: %v", err)
	}
	if err := profile("danger-full-access", "custom").Validate(); err == nil || err.Error() != "Antigravity doesn't take base_instructions" {
		t.Fatalf("instructions: %v", err)
	}
	templates := compiledSchema(t, "templates")
	entry := func(sandbox, instructions string) map[string]any {
		return map[string]any{"agy": map[string]any{"adapter": AntigravityAdapterID, "sandbox": sandbox, "approval_policy": "never", "base_instructions": instructions}}
	}
	if err := templates.Validate(entry("danger-full-access", "")); err != nil {
		t.Fatalf("room schema refused a valid template: %v", err)
	}
	for name, value := range map[string]any{"sandbox": entry("read-only", ""), "instructions": entry("danger-full-access", "x")} {
		if err := templates.Validate(value); err == nil {
			t.Fatalf("room schema accepted a bad %s", name)
		}
	}
	raw, _ := json.Marshal(entry("danger-full-access", ""))
	d, err := (Document{FormatVersion: FormatVersion}).WithSections(raw, json.RawMessage(`{"antigravity_binary":"/opt/agy"}`))
	if err != nil || d.AntigravityBinary != "/opt/agy" || d.Profiles["agy"].AntigravityBinary != "/opt/agy" {
		t.Fatalf("sections: %+v %v", d, err)
	}
}
