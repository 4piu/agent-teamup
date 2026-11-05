package connectorchat

import (
	"context"
	"encoding/json"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// AddCheckedTool preserves the wire arguments for local validation before a
// typed handler can erase presence (notably an explicitly supplied zero).
func AddCheckedTool[In, Out any](server *mcp.Server, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out]) {
	addCheckedTool(server, tool, handler, false)
}

// AddSessionTool checks a Claude own-app call before resolving its session.
// session_id belongs to that route; the shared tool sees only its own fields.
func AddSessionTool[In, Out any](server *mcp.Server, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out]) {
	addCheckedTool(server, tool, handler, true)
}

func addCheckedTool[In, Out any](server *mcp.Server, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out], session bool) {
	if !ValidOneCallMethod(tool.Name) && tool.Name != "join" {
		mcp.AddTool(server, tool, handler)
		return
	}
	if tool.InputSchema == nil {
		tool.InputSchema = CheckedToolSchema[In]()
	}
	mcp.AddTool(server, tool, func(ctx context.Context, request *mcp.CallToolRequest, input In) (*mcp.CallToolResult, Out, error) {
		var zero Out
		raw := request.Params.Arguments
		if err := checkToolObject(raw); err != nil {
			return nil, zero, err
		}
		if session {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				return nil, zero, err
			}
			delete(fields, "session_id")
			var err error
			raw, err = json.Marshal(fields)
			if err != nil {
				return nil, zero, err
			}
		}
		if err := ValidateToolInput(tool.Name, raw); err != nil {
			return nil, zero, err
		}
		return handler(ctx, request, input)
	})
}

// CheckedToolSchema publishes the same bounds enforced by the Go validator.
func CheckedToolSchema[T any]() *jsonschema.Schema {
	schema, err := jsonschema.For[T](nil)
	if err != nil {
		panic(err)
	}
	one, hundred, count := 1.0, 100.0, 1
	if limit := schema.Properties["limit"]; limit != nil {
		limit.Minimum, limit.Maximum = &one, &hundred
	}
	if key := schema.Properties["idempotency_key"]; key != nil {
		key.Pattern = "^[A-Za-z0-9._~-]{1,128}$"
	}
	if format := schema.Properties["format"]; format != nil {
		format.Enum = []any{"text/plain", "text/markdown"}
	}
	if answers := schema.Properties["answers"]; answers != nil {
		answers.MinItems = &count
	}
	return schema
}
