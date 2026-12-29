package httpapi

import (
	"github.com/santhosh-tekuri/jsonschema/v6"
	"strings"
	"sync"
)

// Request schemas from the WORKERVIEW interface. Validate host answers before
// relaying them, including nested required fields and cursor/item bounds.
const workerviewSchemaDocument = `{
  "$defs": {
    "activity": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "text": {
          "type": [
            "string",
            "null"
          ],
          "minLength": 1,
          "maxLength": 120
        }
      },
      "required": [
        "text"
      ]
    },
    "answer": {
      "type": "object",
      "additionalProperties": false,
      "oneOf": [
        {
          "required": [
            "page"
          ]
        },
        {"required": ["commands"]},
        {"required": ["sent"]},
        {"required": ["error"]}
      ],
      "properties": {
        "page": {
          "type": "object",
          "additionalProperties": false,
          "required": [
            "conversation",
            "items",
            "older",
            "newer",
            "replaced"
          ],
          "properties": {
            "conversation": {
              "type": "string"
            },
            "items": {
              "type": "array",
              "maxItems": 100,
              "items": {
                "type": "object",
                "additionalProperties": false,
                "required": [
                  "id",
                  "kind",
                  "at"
                ],
                "properties": {
                  "id": {
                    "type": "string",
                    "maxLength": 256
                  },
                  "kind": {
                    "type": "string",
                    "enum": [
                      "prompt",
                      "reply",
                      "tool",
                      "gap"
                    ]
                  },
                  "text": {
                    "type": "string"
                  },
                  "text_bytes": {
                    "type": "integer",
                    "minimum": 0
                  },
                  "at": {
                    "type": [
                      "string",
                      "null"
                    ],
                    "format": "date-time"
                  },
                  "tool": {
                    "type": "object",
                    "additionalProperties": false,
                    "required": [
                      "name",
                      "summary",
                      "status",
                      "input",
                      "output",
                      "input_bytes",
                      "output_bytes"
                    ],
                    "properties": {
                      "name": {
                        "type": "string"
                      },
                      "summary": {
                        "type": "string",
                        "maxLength": 200
                      },
                      "status": {
                        "type": "string",
                        "enum": [
                          "running",
                          "done",
                          "failed"
                        ]
                      },
                      "input": {
                        "type": "string"
                      },
                      "output": {
                        "type": "string"
                      },
                      "input_bytes": {
                        "type": "integer",
                        "minimum": 0
                      },
                      "output_bytes": {
                        "type": "integer",
                        "minimum": 0
                      }
                    }
                  }
                }
              }
            },
            "older": {
              "type": [
                "string",
                "null"
              ],
              "maxLength": 256
            },
            "newer": {
              "type": "string",
              "maxLength": 256
            },
            "replaced": {
              "type": "boolean"
            }
          }
        },
        "commands": {
          "type": "array",
          "maxItems": 500,
          "items": {
            "type": "object",
            "additionalProperties": false,
            "required": ["name", "description", "hint", "turn"],
            "properties": {
              "name": {"type": "string", "minLength": 1, "maxLength": 128},
              "description": {"type": "string", "maxLength": 1024},
              "hint": {"type": "string", "maxLength": 256},
              "turn": {"type": ["boolean", "null"]}
            }
          }
        },
        "sent": {
          "type": "object",
          "additionalProperties": false,
          "required": ["outcome", "reply"],
          "properties": {
            "outcome": {"enum": ["sent", "done"]},
            "reply": {"type": ["string", "null"], "maxLength": 65536}
          }
        },
        "error": {
          "type": "object",
          "additionalProperties": false,
          "required": [
            "code",
            "text"
          ],
          "properties": {
            "code": {
              "type": "string",
              "enum": [
                "input_invalid",
                "conversation_unreadable",
                "worker_refused"
              ]
            },
            "text": {
              "type": "string",
              "minLength": 1,
              "maxLength": 65536
            }
          },
          "if": {"properties": {"code": {"const": "worker_refused"}}},
          "else": {"properties": {"text": {"maxLength": 500}}}
        }
      }
    }
  }
}`

var workerviewSchemas = sync.OnceValues(func() (map[string]*jsonschema.Schema, error) {
	document, err := jsonschema.UnmarshalJSON(strings.NewReader(workerviewSchemaDocument))
	if err != nil {
		return nil, err
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	const resource = "urn:teamup:workerview"
	if err := compiler.AddResource(resource, document); err != nil {
		return nil, err
	}
	schemas := make(map[string]*jsonschema.Schema)
	for _, name := range []string{"activity", "answer"} {
		schema, err := compiler.Compile(resource + "#/$defs/" + name)
		if err != nil {
			return nil, err
		}
		schemas[name] = schema
	}
	return schemas, nil
})
