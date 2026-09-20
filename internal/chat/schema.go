package chat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	jsonSchema2020URI = "https://json-schema.org/draft/2020-12/schema"
	maxContractDepth  = 64
	maxContractNodes  = 8192
)

// schemaValidator is the narrow portion of the pinned validator used by the
// delivery domain. Keeping it private prevents compiled implementation state
// from entering public DTOs.
type schemaValidator interface {
	Validate(any) error
}

type compiledAgentMethod struct {
	method    AgentMethod
	arguments schemaValidator
	result    schemaValidator
	bytes     int
}

type rejectingSchemaLoader struct{}

func (rejectingSchemaLoader) Load(target string) (any, error) {
	return nil, fmt.Errorf("external schema loading is disabled: %s", target)
}

func compileJSONSchema(input json.RawMessage) (json.RawMessage, schemaValidator, error) {
	return compileJSONSchemaWithLoader(input, rejectingSchemaLoader{})
}

func compileJSONSchemaWithLoader(input json.RawMessage, loader jsonschema.URLLoader) (
	canonical json.RawMessage,
	validator schemaValidator,
	err error,
) {
	defer func() {
		if recovered := recover(); recovered != nil {
			canonical = nil
			validator = nil
			err = fmt.Errorf("schema compiler panic: %v", recovered)
		}
	}()
	if input == nil || len(input) == 0 || len(input) > maxAgentSchemaBytes {
		return nil, nil, errors.New("schema must be a bounded JSON object")
	}
	canonical, err = canonicalJSONObject(input, maxAgentSchemaBytes, false)
	if err != nil {
		return nil, nil, err
	}
	if len(canonical) > maxAgentSchemaBytes {
		return nil, nil, errors.New("canonical schema is too large")
	}
	value, err := decodeBoundedJSON(canonical, true)
	if err != nil {
		return nil, nil, err
	}
	if err := validateSchemaReferences(value); err != nil {
		return nil, nil, err
	}
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(canonical))
	if err != nil {
		return nil, nil, fmt.Errorf("decode schema for compiler: %w", err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(loader)
	const resource = "urn:teamup:agent-method-schema"
	if err := compiler.AddResource(resource, document); err != nil {
		return nil, nil, fmt.Errorf("add in-memory schema: %w", err)
	}
	compiled, err := compiler.Compile(resource)
	if err != nil {
		return nil, nil, fmt.Errorf("compile Draft 2020-12 schema: %w", err)
	}
	return canonical, compiled, nil
}

func validateSchemaReferences(value any) error {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			switch key {
			case "$schema":
				dialect, ok := child.(string)
				if !ok || dialect != jsonSchema2020URI {
					return errors.New("$schema must name the canonical Draft 2020-12 dialect")
				}
			case "$ref", "$dynamicRef":
				target, ok := child.(string)
				if !ok || !strings.HasPrefix(target, "#") {
					return fmt.Errorf("%s must be a fragment-only local reference", key)
				}
			}
			if err := validateSchemaReferences(child); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range typed {
			if err := validateSchemaReferences(child); err != nil {
				return err
			}
		}
	}
	return nil
}

func decodeBoundedJSON(input []byte, requireObject bool) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing JSON value")
	}
	if requireObject {
		if _, ok := value.(map[string]any); !ok {
			return nil, errors.New("JSON value must be an object")
		}
	}
	nodes := 0
	var walk func(any, int) error
	walk = func(current any, depth int) error {
		if depth > maxContractDepth {
			return fmt.Errorf("JSON nesting exceeds %d", maxContractDepth)
		}
		nodes++
		if nodes > maxContractNodes {
			return fmt.Errorf("JSON node count exceeds %d", maxContractNodes)
		}
		switch item := current.(type) {
		case map[string]any:
			for _, child := range item {
				if err := walk(child, depth+1); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range item {
				if err := walk(child, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(value, 1); err != nil {
		return nil, err
	}
	return value, nil
}

func validateContractObject(input json.RawMessage, maximum int, validator schemaValidator) (
	canonical json.RawMessage,
	err error,
) {
	defer func() {
		if recovered := recover(); recovered != nil {
			canonical = nil
			err = fmt.Errorf("schema validator panic: %v", recovered)
		}
	}()
	if maximum < 1 || len(input) == 0 || len(input) > maximum {
		return nil, errors.New("JSON object exceeds its encoded bound")
	}
	canonical, err = canonicalJSONObject(input, maximum, false)
	if err != nil {
		return nil, err
	}
	if len(canonical) > maximum {
		return nil, errors.New("canonical JSON object exceeds its encoded bound")
	}
	value, err := decodeBoundedJSON(canonical, true)
	if err != nil {
		return nil, err
	}
	if validator == nil {
		return nil, errors.New("schema validator is unavailable")
	}
	if err := validator.Validate(value); err != nil {
		return nil, fmt.Errorf("JSON object does not satisfy schema: %w", err)
	}
	return canonical, nil
}
