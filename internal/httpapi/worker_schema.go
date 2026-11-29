package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/4piu/agent-teamup/protocol"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

var workerSchemas = sync.OnceValues(func() (map[string]*jsonschema.Schema, error) {
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(protocol.OpenAPIV1))
	if err != nil {
		return nil, err
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	const resource = "urn:teamup:openapi-v1"
	if err := compiler.AddResource(resource, document); err != nil {
		return nil, err
	}
	schemas := map[string]*jsonschema.Schema{}
	for _, name := range []string{"CapabilityReport", "WorkerReport", "CreateWorkerRequest", "WorkerCommandRequest", "CommandResult"} {
		schema, err := compiler.Compile(resource + "#/components/schemas/" + name)
		if err != nil {
			return nil, err
		}
		schemas[name] = schema
	}
	return schemas, nil
})

// decodeWorkerBody uses the exact committed interface for nested required,
// nullable and bounded fields, after the API's ordinary strict JSON decoding.
func decodeWorkerBody(request *http.Request, target any, schemaName string) error {
	var raw json.RawMessage
	if err := decodeStrict(request, &raw); err != nil {
		return err
	}
	if err := ValidateWorkerDocument(raw, schemaName); err != nil {
		return err
	}
	return json.Unmarshal(raw, target)
}

// ValidateWorkerDocument validates JSON against the committed schema used by
// the room to admit worker requests and reports.
func ValidateWorkerDocument(raw []byte, schemaName string) error {
	schemas, err := workerSchemas()
	if err != nil {
		return fmt.Errorf("compile worker interface: %w", err)
	}
	schema := schemas[schemaName]
	if schema == nil {
		return fmt.Errorf("unknown worker schema %q", schemaName)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	if err := schema.Validate(value); err != nil {
		field := "body"
		var validation *jsonschema.ValidationError
		if errors.As(err, &validation) {
			for len(validation.Causes) > 0 {
				validation = validation.Causes[0]
			}
			parts := append([]string(nil), validation.InstanceLocation...)
			switch cause := validation.ErrorKind.(type) {
			case *kind.Required:
				if len(cause.Missing) > 0 {
					parts = append(parts, cause.Missing[0])
				}
			case *kind.AdditionalProperties:
				if len(cause.Properties) > 0 {
					parts = append(parts, cause.Properties[0])
				}
			}
			if len(parts) > 0 {
				field = strings.Join(parts, ".")
			}
		}
		return &workerFieldError{field: field}
	}
	return nil
}

type workerFieldError struct{ field string }

func (err *workerFieldError) Error() string { return err.field + " is invalid" }
