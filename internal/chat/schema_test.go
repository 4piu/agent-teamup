package chat

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
)

type countingSchemaLoader struct{ calls atomic.Int64 }

func (loader *countingSchemaLoader) Load(string) (any, error) {
	loader.calls.Add(1)
	return map[string]any{}, nil
}

func TestDraft2020SchemaCompilationAndValidation(t *testing.T) {
	schema := json.RawMessage(`{
  "$schema":"https://json-schema.org/draft/2020-12/schema",
  "$defs":{
    "node":{
      "$dynamicAnchor":"node",
      "type":"object",
      "required":["amount"],
      "properties":{
        "amount":{"type":"number","multipleOf":0.1},
        "child":{"$dynamicRef":"#node"}
      },
      "additionalProperties":false
    }
  },
  "allOf":[{"$ref":"#/$defs/node"}]
}`)
	canonical, validator, err := compileJSONSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	if len(canonical) == 0 || validator == nil {
		t.Fatal("schema compiler returned no canonical schema/validator")
	}
	valid := json.RawMessage(`{"child":{"amount":0.2},"amount":0.3}`)
	if got, err := validateContractObject(valid, maxAgentArgumentsBytes, validator); err != nil ||
		string(got) != `{"amount":3e-1,"child":{"amount":2e-1}}` {
		t.Fatalf("valid Draft 2020-12 instance = %s, %v", got, err)
	}
	if _, err := validateContractObject(json.RawMessage(`{"amount":0.31}`), maxAgentArgumentsBytes, validator); err == nil {
		t.Fatal("numeric multipleOf violation was accepted")
	}
	if _, err := validateContractObject(json.RawMessage(`{"amount":0.3,"extra":true}`), maxAgentArgumentsBytes, validator); err == nil {
		t.Fatal("composition/additionalProperties violation was accepted")
	}
}

func TestSchemaCompilationNeverLoadsHTTPFileOrAlternateDialect(t *testing.T) {
	cases := []string{
		`{"$ref":"https://example.invalid/schema"}`,
		`{"$dynamicRef":"file:///tmp/schema.json#node"}`,
		`{"$schema":"file:///tmp/dialect.json","type":"object"}`,
		`{"$schema":"https://json-schema.org/draft/2019-09/schema","type":"object"}`,
		`{"$schema":"https://example.invalid/dialect","type":"object"}`,
	}
	for index, source := range cases {
		loader := &countingSchemaLoader{}
		if _, _, err := compileJSONSchemaWithLoader(json.RawMessage(source), loader); err == nil {
			t.Errorf("unsafe schema case %d compiled", index)
		}
		if got := loader.calls.Load(); got != 0 {
			t.Errorf("unsafe schema case %d invoked loader %d times", index, got)
		}
	}

	loader := &countingSchemaLoader{}
	if _, _, err := compileJSONSchemaWithLoader(json.RawMessage(`{"$ref":"#/$defs/missing"}`), loader); err == nil {
		t.Fatal("unresolved local reference compiled")
	}
	if got := loader.calls.Load(); got != 0 {
		t.Fatalf("unresolved local reference invoked loader %d times", got)
	}
}

func TestSchemaAndInstanceBoundsFailClosedWithoutPanic(t *testing.T) {
	corpus := []json.RawMessage{
		json.RawMessage(`{"$ref":"#"}`),
		json.RawMessage(`{"not":{"not":{"not":{"type":"object"}}}}`),
		json.RawMessage(`{"allOf":[{"$ref":"#/$defs/a"}],"$defs":{"a":{"$ref":"#/$defs/a"}}}`),
		json.RawMessage(`{"patternProperties":{"(a+)+$":{"type":"string"}}}`),
	}
	for index, source := range corpus {
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Errorf("adversarial schema %d panicked: %v", index, recovered)
				}
			}()
			_, _, _ = compileJSONSchema(source)
		}()
	}

	_, validator, err := compileJSONSchema(json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	deep := `{"value":0}`
	for index := 0; index < maxContractDepth; index++ {
		deep = `{"child":` + deep + `}`
	}
	if _, err := validateContractObject(json.RawMessage(deep), maxAgentArgumentsBytes, validator); err == nil ||
		!strings.Contains(err.Error(), "nesting") {
		t.Fatalf("deep instance error = %v", err)
	}

	items := make([]string, maxContractNodes)
	for index := range items {
		items[index] = "0"
	}
	wide := fmt.Sprintf(`{"items":[%s]}`, strings.Join(items, ","))
	if _, err := validateContractObject(json.RawMessage(wide), maxAgentArgumentsBytes, validator); err == nil ||
		!strings.Contains(err.Error(), "node count") {
		t.Fatalf("wide instance error = %v", err)
	}
}
